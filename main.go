package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

// --- Configuration ---

type ConnectConfig struct {
	StdioCmd string
	HttpURL  string
}

// --- Styles ---

var (
	appStyle = lipgloss.NewStyle().Padding(1, 2)

	titleStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#FFFDF5")).
			Background(lipgloss.Color("#25A065")).
			Padding(0, 1)

	headerStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("205")).
			Bold(true)

	errorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#FF0000")).
			Bold(true)

	labelStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			MarginRight(1)

	resultHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("212")). // Pink/Magenta
				MarginBottom(1)

	resultLabelStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("243")). // Grey
				MarginRight(1)

	resultTextStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("255")) // White

	resultErrorStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#FF0000")).
				Bold(true)
)

// --- Domain Models ---

type AppState int

const (
	StateConnecting AppState = iota
	StateBrowsing
	StateForm
	StateResult
	StateError
)

type FormField struct {
	Name        string
	Type        string
	Description string
	Required    bool
	Input       textinput.Model
}

type ListItem struct {
	title       string
	desc        string
	itemType    string // "tool", "resource", "prompt"
	originalObj any    // The actual mcp.Tool, mcp.Resource, etc.
}

func (i ListItem) Title() string       { return i.title }
func (i ListItem) Description() string { return i.desc }
func (i ListItem) FilterValue() string { return i.title }

// --- Tea Model ---

type model struct {
	config    ConnectConfig
	mcpClient *client.Client
	ctx       context.Context
	cancel    context.CancelFunc

	state         AppState
	width, height int

	// UI Components
	spinner    spinner.Model
	list       list.Model
	viewport   viewport.Model
	formFields []FormField
	focusIndex int

	// Data
	activeTool *mcp.Tool
	err        error
}

// --- Messages ---

type clientConnectedMsg struct {
	client *client.Client
}

type toolsLoadedMsg []mcp.Tool

type toolResultMsg string

type errMsg error

// --- Commands ---

func connectCmd(ctx context.Context, cfg ConnectConfig) tea.Cmd {
	return func() tea.Msg {
		// Create a context with timeout for the initial connection handshake
		// This prevents getting stuck forever if the stdio process starts but sends no data
		connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()

		var c *client.Client
		var err error

		if cfg.StdioCmd != "" {
			// Simple argument parsing: split by space
			parts := strings.Fields(cfg.StdioCmd)
			if len(parts) == 0 {
				return errMsg(fmt.Errorf("empty command"))
			}
			cmd := parts[0]
			var args []string
			if len(parts) > 1 {
				args = parts[1:]
			}

			// Initialize Stdio Client
			c, err = client.NewStdioMCPClient(cmd, nil, args...)
		} else {
			// Initialize HTTP/SSE Client
			c, err = client.NewSSEMCPClient(cfg.HttpURL)
		}

		if err != nil {
			return errMsg(fmt.Errorf("failed to create client: %w", err))
		}

		// Start the connection
		err = c.Start(connectCtx)
		if err != nil {
			return errMsg(fmt.Errorf("failed to start client (check if server is running): %w", err))
		}

		// Initialize MCP Protocol
		initReq := mcp.InitializeRequest{}
		initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
		initReq.Params.ClientInfo = mcp.Implementation{
			Name:    "mcp-browser-tui",
			Version: "1.0.0",
		}
		initReq.Params.Capabilities = mcp.ClientCapabilities{}

		_, err = c.Initialize(connectCtx, initReq)
		if err != nil {
			return errMsg(fmt.Errorf("failed to initialize MCP protocol: %w", err))
		}

		return clientConnectedMsg{client: c}
	}
}

func fetchToolsCmd(ctx context.Context, c *client.Client) tea.Cmd {
	return func() tea.Msg {
		// Fetch tools
		listReq := mcp.ListToolsRequest{}
		resp, err := c.ListTools(ctx, listReq)
		if err != nil {
			return errMsg(fmt.Errorf("failed to list tools: %w", err))
		}
		return toolsLoadedMsg(resp.Tools)
	}
}

func executeToolCmd(ctx context.Context, c *client.Client, toolName string, args map[string]interface{}) tea.Cmd {
	return func() tea.Msg {
		req := mcp.CallToolRequest{}
		req.Params.Name = toolName
		req.Params.Arguments = args

		// 30s timeout for tool execution
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()

		res, err := c.CallTool(callCtx, req)
		if err != nil {
			return errMsg(fmt.Errorf("tool execution failed: %w", err))
		}

		formattedOutput := formatToolResult(res)
		return toolResultMsg(formattedOutput)
	}
}

// --- Initialization ---

func initialModel(cfg ConnectConfig) model {
	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("205"))

	l := list.New([]list.Item{}, list.NewDefaultDelegate(), 0, 0)
	l.Title = "Available Tools"
	l.SetShowHelp(false)

	vp := viewport.New(0, 0)

	ctx, cancel := context.WithCancel(context.Background())

	return model{
		config:   cfg,
		ctx:      ctx,
		cancel:   cancel,
		state:    StateConnecting,
		spinner:  s,
		list:     l,
		viewport: vp,
	}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(
		m.spinner.Tick,
		connectCmd(m.ctx, m.config),
	)
}

// --- Update Loop ---

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	// Global Key Handling
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			if m.mcpClient != nil {
				m.mcpClient.Close()
			}
			m.cancel()
			return m, tea.Quit
		}

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.list.SetWidth(msg.Width - 4)
		m.list.SetHeight(msg.Height - 4)
		m.viewport.Width = msg.Width - 4
		m.viewport.Height = msg.Height - 8
		return m, nil

	// State Transitions
	case clientConnectedMsg:
		m.mcpClient = msg.client
		return m, fetchToolsCmd(m.ctx, m.mcpClient)

	case toolsLoadedMsg:
		m.state = StateBrowsing
		var items []list.Item
		for _, t := range msg {
			items = append(items, ListItem{
				title:       t.Name,
				desc:        t.Description,
				itemType:    "tool",
				originalObj: t,
			})
		}
		m.list.SetItems(items)
		return m, nil

	case toolResultMsg:
		m.state = StateResult
		m.viewport.SetContent(string(msg))
		m.viewport.GotoTop()
		return m, nil

	case errMsg:
		m.state = StateError
		m.err = msg
		return m, nil

	case spinner.TickMsg:
		if m.state == StateConnecting {
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
	}

	// State Specific Logic
	switch m.state {
	case StateBrowsing:
		switch msg := msg.(type) {
		case tea.KeyMsg:
			if msg.String() == "enter" {
				if i, ok := m.list.SelectedItem().(ListItem); ok {
					if i.itemType == "tool" {
						tool := i.originalObj.(mcp.Tool)
						m.activeTool = &tool
						m.state = StateForm
						m.generateForm(tool)
						return m, nil
					}
				}
			}
		}
		m.list, cmd = m.list.Update(msg)
		cmds = append(cmds, cmd)

	case StateForm:
		switch msg := msg.(type) {
		case tea.KeyMsg:
			switch msg.String() {
			case "esc":
				m.state = StateBrowsing
				m.activeTool = nil
				return m, nil
			case "enter":
				if m.focusIndex == len(m.formFields) {
					// Run button pressed
					m.state = StateResult
					m.viewport.SetContent("Running tool...")
					return m, m.triggerToolExecution()
				}
				// Otherwise move next
				fallthrough
			case "tab", "down":
				m.focusIndex = (m.focusIndex + 1) % (len(m.formFields) + 1)
				cmds = append(cmds, m.updateFocus())
			case "shift+tab", "up":
				m.focusIndex--
				if m.focusIndex < 0 {
					m.focusIndex = len(m.formFields)
				}
				cmds = append(cmds, m.updateFocus())
			}
		}
		// Update inputs
		for i := range m.formFields {
			m.formFields[i].Input, cmd = m.formFields[i].Input.Update(msg)
			cmds = append(cmds, cmd)
		}

	case StateResult, StateError:
		switch msg := msg.(type) {
		case tea.KeyMsg:
			if msg.String() == "esc" {
				m.state = StateBrowsing
				return m, nil
			}
		}
		m.viewport, cmd = m.viewport.Update(msg)
		cmds = append(cmds, cmd)
	}

	return m, tea.Batch(cmds...)
}

// --- Helpers ---

func (m *model) generateForm(t mcp.Tool) {
	m.formFields = []FormField{}
	m.focusIndex = 0

	for name, propInterface := range t.InputSchema.Properties {
		prop, ok := propInterface.(map[string]any)
		if !ok {
			continue
		}

		inputType := "text"
		if t, ok := prop["type"].(string); ok {
			inputType = t
		}

		desc := ""
		if d, ok := prop["description"].(string); ok {
			desc = d
		}

		ti := textinput.New()
		ti.Cursor.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("63"))
		ti.Placeholder = desc
		ti.CharLimit = 1000
		ti.Width = m.width - 10

		if inputType == "integer" || inputType == "number" {
			ti.Placeholder = fmt.Sprintf("%s (number)", desc)
		}

		m.formFields = append(m.formFields, FormField{
			Name:        name,
			Type:        inputType,
			Description: desc,
			Input:       ti,
		})
	}

	// Stable sort for consistent UI
	sort.Slice(m.formFields, func(i, j int) bool {
		return m.formFields[i].Name < m.formFields[j].Name
	})

	m.updateFocus()
}

func (m *model) updateFocus() tea.Cmd {
	var cmds []tea.Cmd
	for i := 0; i < len(m.formFields); i++ {
		if i == m.focusIndex {
			cmds = append(cmds, m.formFields[i].Input.Focus())
			m.formFields[i].Input.PromptStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("205"))
			m.formFields[i].Input.TextStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("205"))
		} else {
			m.formFields[i].Input.Blur()
			m.formFields[i].Input.PromptStyle = lipgloss.NewStyle()
			m.formFields[i].Input.TextStyle = lipgloss.NewStyle()
		}
	}
	return tea.Batch(cmds...)
}

func (m *model) triggerToolExecution() tea.Cmd {
	args := make(map[string]interface{})

	for _, field := range m.formFields {
		val := field.Input.Value()
		if val == "" {
			continue
		}

		switch field.Type {
		case "integer", "number":
			if i, err := strconv.Atoi(val); err == nil {
				args[field.Name] = i
			} else if f, err := strconv.ParseFloat(val, 64); err == nil {
				args[field.Name] = f
			} else {
				args[field.Name] = val // Fallback
			}
		case "boolean":
			b := strings.ToLower(val) == "true" || val == "1"
			args[field.Name] = b
		default:
			args[field.Name] = val
		}
	}

	return executeToolCmd(m.ctx, m.mcpClient, m.activeTool.Name, args)
}

// --- View ---

func (m model) View() string {
	switch m.state {
	case StateConnecting:
		return fmt.Sprintf("\n\n   %s Connecting to MCP Server...\n\n", m.spinner.View())

	case StateError:
		return fmt.Sprintf("\n\n%s\n%s\n\n(Ctrl+C to quit)\n",
			titleStyle.Render(" Error "),
			errorStyle.Render(m.err.Error()),
		)

	case StateBrowsing:
		return appStyle.Render(m.list.View())

	case StateForm:
		var b strings.Builder
		b.WriteString(titleStyle.Render(fmt.Sprintf("Configure: %s", m.activeTool.Name)) + "\n\n")
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Render(m.activeTool.Description) + "\n\n")

		for i, field := range m.formFields {
			b.WriteString(labelStyle.Render(field.Name))
			b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("238")).Render("("+field.Type+")") + "\n")
			b.WriteString(field.Input.View() + "\n\n")
			if i == m.focusIndex {
				// Visual indicator handled by Input styles in updateFocus
			}
		}

		btnStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
		if m.focusIndex == len(m.formFields) {
			btnStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("205")).Bold(true)
		}
		b.WriteString(btnStyle.Render("[ Execute Tool ]") + "\n\n")
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("238")).Render("Esc: Back | Tab: Next Field | Enter: Execute"))

		return appStyle.Render(b.String())

	case StateResult:
		content := fmt.Sprintf("%s\n\n%s\n\n%s",
			titleStyle.Render(" Result "),
			m.viewport.View(),
			lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Render("Esc: Back | Ctrl+C: Quit"),
		)
		return appStyle.Render(content)
	}

	return ""
}

func formatToolResult(res *mcp.CallToolResult) string {
	var b strings.Builder

	// 1. Header: Status
	if res.IsError {
		b.WriteString(resultErrorStyle.Render("✖ Tool Execution Failed"))
	} else {
		b.WriteString(titleStyle.Render("✔ Tool Execution Successful"))
	}
	b.WriteString("\n\n")

	// 2. Iterate through Content list
	for i, content := range res.Content {
		// Separator between multiple content items
		if i > 0 {
			b.WriteString(lipgloss.NewStyle().
				BorderStyle(lipgloss.NormalBorder()).
				BorderTop(true).
				Foreground(lipgloss.Color("238")).
				Width(60).
				Render("") + "\n")
		}

		// Type Switch to handle Text vs Image vs Embedded
		switch c := content.(type) {
		case mcp.TextContent:
			// Header for the field
			b.WriteString(resultLabelStyle.Render(fmt.Sprintf("[%s]", c.Type)))
			b.WriteString("\n")

			// The actual text, unquoted and unescaped automatically by Go's string handling
			b.WriteString(resultTextStyle.Render(c.Text))

		case mcp.ImageContent:
			b.WriteString(resultLabelStyle.Render(fmt.Sprintf("[%s]", c.Type)))
			b.WriteString("\n")
			b.WriteString(fmt.Sprintf("Image (%s): %s...", c.MIMEType, truncateString(c.Data, 30)))

		case mcp.EmbeddedResource:
			b.WriteString(resultLabelStyle.Render(fmt.Sprintf("[%s]", c.Type)))
			b.WriteString("\n")
			b.WriteString("Embedded Resource received (preview not implemented)")

		default:
			// Fallback for unknown types or map[string]any
			b.WriteString(resultLabelStyle.Render("[Unknown Content]"))
			b.WriteString("\n")
			jsonBytes, _ := json.MarshalIndent(c, "", "  ")
			b.WriteString(string(jsonBytes))
		}

		b.WriteString("\n")
	}

	return b.String()
}

func truncateString(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func main() {
	stdioCmd := flag.String("stdio", "", "Command to execute for stdio transport")
	httpURL := flag.String("http", "", "URL for HTTP transport")
	flag.Parse()

	if *stdioCmd == "" && *httpURL == "" {
		fmt.Println("Error: No transport specified.")
		fmt.Println("Usage: mcp-browser --stdio \"npx -y @modelcontextprotocol/server-filesystem /tmp\"")
		fmt.Println("   OR: mcp-browser --http \"http://localhost:8080/sse\"")
		os.Exit(1)
	}

	config := ConnectConfig{
		StdioCmd: *stdioCmd,
		HttpURL:  *httpURL,
	}

	p := tea.NewProgram(initialModel(config), tea.WithAltScreen())

	if _, err := p.Run(); err != nil {
		fmt.Println("Error running program:", err)
		os.Exit(1)
	}
}
