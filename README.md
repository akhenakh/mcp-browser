# MCP Browser / Debugger

A Terminal User Interface (TUI) for inspecting and testing your [Model Context Protocol](https://modelcontextprotocol.io) servers. Browse tools, auto-generate forms from schemas, and execute commands.

![MCP-browser](./img/mcp-browser0.png)
![MCP-browser](./img/mcp-browser.png)

## Build & Install

```bash
go install gitub.com/akhenakh/mcp-browser@latest
```

## Usage

**Stdio (e.g., Filesystem Server):**
```bash
mcp-browser --stdio "codemcp"
```

**HTTP (SSE):**
```bash
mcp-browser --http "http://localhost:8080/sse"
```
