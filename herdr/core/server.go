package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
)

// ServerStatus returns the core's identity, version, process, holders
// and terminal counts (server.status).
//
// Errors: ErrUnsupported, and connection errors.
func (c *Client) ServerStatus(ctx context.Context) (*ServerStatus, error) {
	var s ServerStatus
	if err := c.do(ctx, "server.status", emptyParams{}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// StopServer stops the core and its programs (server.stop). Kept
// terminals stay pending and get new shells when the core next starts.
// The connection ends afterwards.
//
// Errors: ErrUnsupported, and connection errors.
func (c *Client) StopServer(ctx context.Context) error {
	return c.do(ctx, "server.stop", emptyParams{}, &stopResult{})
}

// RestartServer restarts the core in a planned way (after an update):
// screens are saved, programs keep running and the next core adopts them
// (server.restart). env, when not nil, replaces the next core's
// environment and must contain PATH; it needs the core's
// "restart_environment" feature. nil keeps this core's environment. The
// connection ends afterwards.
//
// Errors: a *Error with KindInvalidParams; ErrUnsupported, also when env
// is set and the core lacks "restart_environment"; ErrInvalid when env
// lacks PATH.
func (c *Client) RestartServer(ctx context.Context, env map[string]string) error {
	const method = "server.restart"
	if env != nil {
		if !c.Supports("restart_environment") {
			return fmt.Errorf("core: %s: %w: feature restart_environment", method, ErrUnsupported)
		}
		if env["PATH"] == "" {
			return fmt.Errorf("core: %s: %w: environment without PATH", method, ErrInvalid)
		}
	}
	return c.do(ctx, method, restartParams{Environment: maps.Clone(env)}, &stopResult{})
}

// Templates returns the templates the core can run by name
// (templates.list).
//
// Errors: ErrUnsupported, and connection errors.
func (c *Client) Templates(ctx context.Context) ([]TemplateInfo, error) {
	var r templatesResult
	if err := c.do(ctx, "templates.list", emptyParams{}, &r); err != nil {
		return nil, err
	}
	if r.Templates == nil {
		r.Templates = []TemplateInfo{}
	}
	return r.Templates, nil
}

// Discover returns the core's whole API as an OpenRPC document
// (rpc.discover).
//
// Errors: ErrUnsupported, and connection errors.
func (c *Client) Discover(ctx context.Context) (json.RawMessage, error) {
	var doc json.RawMessage
	if err := c.do(ctx, "rpc.discover", emptyParams{}, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}
