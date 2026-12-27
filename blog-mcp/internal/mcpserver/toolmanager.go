package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrToolNotFound 表示要操作的工具不在当前服务注册表中。
var ErrToolNotFound = errors.New("工具不存在")

// ToolInfo 是 MCP 工具在管理页面中展示的信息。
type ToolInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description"`
	// Group 是 read 或 write：读工具不会修改数据，写工具会创建、修改或删除数据。
	Group       string `json:"group"`
	Enabled     bool   `json:"enabled"`
	ReadOnly    bool   `json:"readOnly"`
	Destructive bool   `json:"destructive"`
	Idempotent  bool   `json:"idempotent"`
}

// ToolStatus 是工具启用情况汇总，附带当前服务模式和版本。
type ToolStatus struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	Mode           string `json:"mode"`
	ReadOnly       bool   `json:"readOnly"`
	Total          int    `json:"total"`
	Enabled        int    `json:"enabled"`
	Disabled       int    `json:"disabled"`
	ServiceEnabled bool   `json:"serviceEnabled"`
}

type toolEntry struct {
	info    ToolInfo
	install func()
}

// ToolManager 负责按管理员设置动态注册或移除 MCP 工具，并把禁用列表持久化到 JSON 文件。
type ToolManager struct {
	mu        sync.RWMutex
	server    *mcp.Server
	entries   map[string]*toolEntry
	order     []string
	enabled   map[string]bool
	stateFile string
	logger    *slog.Logger
	// serviceEnabled 是 MCP 服务总开关, 停用后 HTTP 端点拒绝请求, 但仍可通过管理接口重新启用。
	serviceEnabled bool
}

type persistedToolState struct {
	Disabled []string `json:"disabled"`
	// ServiceEnabled 缺省(旧状态文件或未设置)视为启用。
	ServiceEnabled *bool `json:"serviceEnabled,omitempty"`
}

func newToolManager(server *mcp.Server, stateFile string, logger *slog.Logger) *ToolManager {
	return &ToolManager{
		server:         server,
		entries:        make(map[string]*toolEntry),
		enabled:        make(map[string]bool),
		stateFile:      stateFile,
		logger:         logger,
		serviceEnabled: true,
	}
}

func (m *ToolManager) register(tool *mcp.Tool, group string, install func()) {
	annotations := tool.Annotations
	info := ToolInfo{
		Name:        tool.Name,
		Title:       tool.Title,
		Description: tool.Description,
		Group:       group,
		ReadOnly:    group == "read",
		Destructive: group == "write",
	}
	if annotations != nil {
		if annotations.ReadOnlyHint {
			info.ReadOnly = true
		}
		if annotations.DestructiveHint != nil {
			info.Destructive = *annotations.DestructiveHint
		}
		if annotations.IdempotentHint {
			info.Idempotent = true
		}
	}
	m.entries[tool.Name] = &toolEntry{info: info, install: install}
	m.order = append(m.order, tool.Name)
	m.enabled[tool.Name] = true
	install()
}

// loadState 在服务开始接受连接前读取已保存的禁用列表，并移除对应工具。
// 状态文件损坏时返回错误，避免悄悄把所有被禁用（尤其危险写）的工具重新暴露。
func (m *ToolManager) loadState() error {
	if m.stateFile == "" {
		return nil
	}
	data, err := os.ReadFile(m.stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 MCP 工具状态文件 %s: %w", m.stateFile, err)
	}
	var state persistedToolState
	if err := json.Unmarshal(data, &state); err != nil {
		return fmt.Errorf("解析 MCP 工具状态文件 %s: %w", m.stateFile, err)
	}
	if state.ServiceEnabled != nil {
		m.serviceEnabled = *state.ServiceEnabled
	}
	for _, name := range state.Disabled {
		if _, ok := m.entries[name]; !ok {
			m.logger.Warn("忽略状态文件中未知的 MCP 工具", "tool", name)
			continue
		}
		m.server.RemoveTools(name)
		m.enabled[name] = false
	}
	return nil
}

func (m *ToolManager) persistLocked() error {
	if m.stateFile == "" {
		return nil
	}
	state := persistedToolState{Disabled: []string{}}
	for _, name := range m.order {
		if !m.enabled[name] {
			state.Disabled = append(state.Disabled, name)
		}
	}
	state.ServiceEnabled = &m.serviceEnabled
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(m.stateFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建 MCP 工具状态目录 %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".blog-mcp-state-*.tmp")
	if err != nil {
		return fmt.Errorf("创建 MCP 工具状态临时文件: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, m.stateFile); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("替换 MCP 工具状态文件 %s: %w", m.stateFile, err)
	}
	return nil
}

func (m *ToolManager) infoLocked(name string) ToolInfo {
	entry := m.entries[name]
	info := entry.info
	info.Enabled = m.enabled[name]
	return info
}

// List 按注册顺序返回全部工具及其启用状态。
func (m *ToolManager) List() []ToolInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := make([]ToolInfo, 0, len(m.order))
	for _, name := range m.order {
		list = append(list, m.infoLocked(name))
	}
	return list
}

// Get 返回单个工具的信息。
func (m *ToolManager) Get(name string) (ToolInfo, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.entries[name]; !ok {
		return ToolInfo{}, false
	}
	return m.infoLocked(name), true
}

// SetEnabled 启用或停用一个工具：先持久化再立即生效；持久化失败时不改变运行状态。
func (m *ToolManager) SetEnabled(name string, enabled bool) (ToolInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.entries[name]
	if !ok {
		return ToolInfo{}, ErrToolNotFound
	}
	current := m.enabled[name]
	if current == enabled {
		return m.infoLocked(name), nil
	}
	m.enabled[name] = enabled
	if err := m.persistLocked(); err != nil {
		m.enabled[name] = current
		return ToolInfo{}, err
	}
	if enabled {
		entry.install()
		m.logger.Info("MCP 工具已启用", "tool", name)
	} else {
		m.server.RemoveTools(name)
		m.logger.Info("MCP 工具已禁用", "tool", name)
	}
	return m.infoLocked(name), nil
}

// ServiceEnabled 返回 MCP 服务总开关的当前状态。
func (m *ToolManager) ServiceEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.serviceEnabled
}

// SetServiceEnabled 启用或停用 MCP 服务: 先持久化再立即生效, 持久化失败时不改变运行状态。
func (m *ToolManager) SetServiceEnabled(enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.serviceEnabled == enabled {
		return nil
	}
	m.serviceEnabled = enabled
	if err := m.persistLocked(); err != nil {
		m.serviceEnabled = !enabled
		return err
	}
	if enabled {
		m.logger.Info("MCP 服务已启用")
	} else {
		m.logger.Info("MCP 服务已停用", "hint", "MCP 端点将返回 503，可在管理接口或博客后台重新启用")
	}
	return nil
}

// Status 返回指定模式下的工具启用情况汇总。
func (m *ToolManager) Status(version, mode string) ToolStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	status := ToolStatus{
		Name:           serverName,
		Version:        version,
		Mode:           mode,
		ReadOnly:       mode == "readonly",
		Total:          len(m.order),
		ServiceEnabled: m.serviceEnabled,
	}
	for _, name := range m.order {
		if m.enabled[name] {
			status.Enabled++
		} else {
			status.Disabled++
		}
	}
	return status
}

// Close 无需释放资源；提供只是为了明确管理器生命周期跟随服务器。
// 状态在每次修改时已经持久化。
