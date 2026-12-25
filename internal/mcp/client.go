package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Client struct {
	cfg     ServerConfig
	client  *mcp.Client
	session *mcp.ClientSession
	mu      sync.RWMutex
}

func NewClient(cfg ServerConfig) *Client {
	sdkClient := mcp.NewClient(&mcp.Implementation{
		Name:    "mcp-hub",
		Version: "0.1.0",
	}, nil)

	return &Client{
		cfg:    cfg,
		client: sdkClient,
	}
}

func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.session != nil {
		return fmt.Errorf("client %q is already connected", c.cfg.Name)
	}

	if c.cfg.Command == "" {
		return fmt.Errorf("server %q has empty command", c.cfg.Name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Do not tie the long-lived child process lifetime to the short-lived
	// startup/handshake context; Close() manages process shutdown cleanly.
	cmd := exec.Command(c.cfg.Command, c.cfg.Args...)

	if len(c.cfg.Env) > 0 {
		cmd.Env = os.Environ()
		for k, v := range c.cfg.Env {
			cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
		}
	}

	cmd.Stderr = os.Stderr

	transport := &mcp.CommandTransport{
		Command: cmd,
	}

	session, err := c.client.Connect(ctx, transport, nil)
	if err != nil {
		return fmt.Errorf("failed to initialize MCP connection for %q: %w", c.cfg.Name, err)
	}

	c.session = session
	return nil
}

// Ping verifies that the underlying MCP server session is still alive and responsive.
func (c *Client) Ping(ctx context.Context) error {
	c.mu.RLock()
	session := c.session
	c.mu.RUnlock()

	if session == nil {
		return fmt.Errorf("client %q is not connected", c.cfg.Name)
	}

	err := session.Ping(ctx, nil)
	if err == nil {
		return nil
	}

	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeMethodNotFound {
		// Protocol versions >= 2026-07-28 remove ping; verify liveness via ListTools.
		if _, listErr := session.ListTools(ctx, nil); listErr != nil {
			return fmt.Errorf("health check failed for %q: %w", c.cfg.Name, listErr)
		}
		return nil
	}

	return fmt.Errorf("ping failed for %q: %w", c.cfg.Name, err)
}

func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	c.mu.RLock()
	session := c.session
	c.mu.RUnlock()

	if session == nil {
		return nil, fmt.Errorf("client %q is not connected", c.cfg.Name)
	}

	res, err := session.ListTools(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to list tools from %q: %w", c.cfg.Name, err)
	}

	tools := make([]Tool, 0, len(res.Tools))
	for _, t := range res.Tools {
		tools = append(tools, Tool{
			QualifiedName: FormatQualifiedName(c.cfg.Name, t.Name),
			ServerName:    c.cfg.Name,
			Name:          t.Name,
			Description:   t.Description,
			InputSchema:   t.InputSchema,
		})
	}

	return tools, nil
}

func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (*ToolResult, error) {
	c.mu.RLock()
	session := c.session
	c.mu.RUnlock()

	if session == nil {
		return nil, fmt.Errorf("client %q is not connected", c.cfg.Name)
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		return nil, fmt.Errorf("RPC error calling tool %q on %q : %w", name, c.cfg.Name, err)
	}

	result := &ToolResult{
		IsError: res.IsError,
		Content: make([]string, 0, len(res.Content)),
	}

	for _, block := range res.Content {
		if textContent, ok := block.(*mcp.TextContent); ok {
			result.Content = append(result.Content, textContent.Text)
		} else {
			result.Content = append(result.Content, fmt.Sprintf("%v", block))
		}
	}

	if res.IsError {
		return result, fmt.Errorf("tool %q on %q returned an execution error: %v", name, c.cfg.Name, result.Content)
	}

	return result, nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.session == nil {
		return nil
	}

	err := c.session.Close()
	c.session = nil

	if err != nil && err != io.EOF {
		return fmt.Errorf("error closing session for %q: %w", c.cfg.Name, err)
	}

	return nil
}
