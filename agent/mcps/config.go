// Package mcps connects external MCP servers and registers their tools
// in the agent TUI alongside the built-in tools.
package mcps

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// ServerConfig describes one MCP server: either a local command (stdio)
// or an HTTP endpoint (streamable HTTP).
type ServerConfig struct {
	Name    string            `json:"name"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
}

// Config is the content of ~/.ollama/mcp.json.
type Config struct {
	Servers         []ServerConfig `json:"servers"`
	RequireApproval *bool          `json:"require_approval,omitempty"` // default: true
}

// Approval reports whether MCP tools ask for user approval before use.
func (c *Config) Approval() bool {
	if c == nil || c.RequireApproval == nil {
		return true
	}
	return *c.RequireApproval
}

// DefaultPath is the location of the MCP config file.
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ollama/mcp.json"
	}
	return filepath.Join(home, ".ollama", "mcp.json")
}

// Load reads and validates the MCP config file. A missing file is not an
// error: it means no external MCP servers are configured.
//
// Two config shapes are accepted:
//
//  1. Native (order-preserving, "servers" array):
//     {"servers": [{"name": "x", "command": "...", "args": [...]}]}
//  2. Claude/Cursor-style map ("mcpServers" object):
//     {"mcpServers": {"x": {"command": "...", "args": [...]}}}
//     Server names are taken from the map keys; entries may also carry
//     "command"/"args"/"env"/"url" inline. Map order is not guaranteed by
//     JSON, so server order in this shape is arbitrary.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{}, nil
		}
		return nil, fmt.Errorf("read mcp config: %w", err)
	}
	cfg, err := parseConfig(data)
	if err != nil {
		return nil, err
	}
	for i, s := range cfg.Servers {
		if s.Name == "" {
			cfg.Servers[i].Name = fmt.Sprintf("server%d", i+1)
		}
		if (s.Command == "") == (s.URL == "") {
			return nil, fmt.Errorf("mcp server %q must define either \"command\" or \"url\"", s.Name)
		}
	}
	return cfg, nil
}

// parseConfig decodes either config shape. A plain struct unmarshal cannot
// serve both: the "mcpServers" object form has no "servers" array, and a
// map-based decode would lose the deterministic order of the array form.
func parseConfig(data []byte) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("parse mcp config: %w", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("parse mcp config: top-level value must be an object")
	}
	cfg := &Config{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("parse mcp config: %w", err)
		}
		key, _ := keyTok.(string)
		switch key {
		case "servers":
			if err := decodeServers(dec, cfg); err != nil {
				return nil, err
			}
		case "mcpServers":
			if err := decodeMCPServers(dec, cfg); err != nil {
				return nil, err
			}
		case "require_approval":
			var b bool
			if err := dec.Decode(&b); err != nil {
				return nil, fmt.Errorf("parse mcp config: require_approval: %w", err)
			}
			cfg.RequireApproval = &b
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, fmt.Errorf("parse mcp config: %w", err)
			}
		}
	}
	if _, err := dec.Token(); err != nil { // consume closing '}'
		return nil, fmt.Errorf("parse mcp config: %w", err)
	}
	return cfg, nil
}

func decodeServers(dec *json.Decoder, cfg *Config) error {
	tok, err := dec.Token()
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return fmt.Errorf("parse mcp config: \"servers\" must be an array")
	}
	for dec.More() {
		var s ServerConfig
		if err := dec.Decode(&s); err != nil {
			return fmt.Errorf("parse mcp config: servers[%d]: %w", len(cfg.Servers), err)
		}
		cfg.Servers = append(cfg.Servers, s)
	}
	_, err = dec.Token() // closing ']'
	return err
}

func decodeMCPServers(dec *json.Decoder, cfg *Config) error {
	tok, err := dec.Token()
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("parse mcp config: \"mcpServers\" must be an object")
	}
	for dec.More() {
		nameTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("parse mcp config: mcpServers: %w", err)
		}
		name, _ := nameTok.(string)
		var s ServerConfig
		if err := dec.Decode(&s); err != nil {
			return fmt.Errorf("parse mcp config: mcpServers[%q]: %w", name, err)
		}
		if s.Name == "" {
			s.Name = name
		}
		cfg.Servers = append(cfg.Servers, s)
	}
	_, err = dec.Token() // closing '}'
	return err
}
