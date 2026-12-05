// Package webapi is the agent's client for the web app's /api/agent routes:
// pairing, heartbeat and offline.
package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const requestTimeout = 10 * time.Second

var (
	ErrUnauthorized = errors.New("webapi: agent key rejected")
	ErrBadPairCode  = errors.New("webapi: pairing code invalid or expired")
)

type Client struct {
	base string
	http *http.Client
}

func NewClient(webBaseURL string) *Client {
	return &Client{
		base: strings.TrimSuffix(webBaseURL, "/"),
		http: &http.Client{Timeout: requestTimeout},
	}
}

type Heartbeat struct {
	URL        string    `json:"url"`
	Version    string    `json:"version"`
	FreeBytes  uint64    `json:"freeBytes"`
	TotalBytes uint64    `json:"totalBytes"`
	StartedAt  time.Time `json:"startedAt"`
}

func (c *Client) Heartbeat(ctx context.Context, agentKey string, hb Heartbeat) error {
	return c.post(ctx, "/api/agent/heartbeat", agentKey, hb, nil)
}

func (c *Client) Offline(ctx context.Context, agentKey string) error {
	return c.post(ctx, "/api/agent/offline", agentKey, struct{}{}, nil)
}

type PairResult struct {
	AgentKey   string `json:"agentKey"`
	PublicKey  string `json:"publicKey"`
	WebBaseURL string `json:"webBaseUrl"`
}

// Pair swaps a one-time code shown on the website for the agent's keys.
func (c *Client) Pair(ctx context.Context, code string) (PairResult, error) {
	var out PairResult
	err := c.post(ctx, "/api/agent/pair", "", map[string]string{"code": code}, &out)
	if errors.Is(err, ErrUnauthorized) {
		return PairResult{}, ErrBadPairCode
	}
	if err != nil {
		return PairResult{}, err
	}
	if out.AgentKey == "" || out.PublicKey == "" {
		return PairResult{}, fmt.Errorf("webapi: pairing response incomplete")
	}
	return out, nil
}

func (c *Client) post(ctx context.Context, path, agentKey string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("webapi: encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("webapi: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if agentKey != "" {
		req.Header.Set("Authorization", "Bearer "+agentKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("webapi: %s: %w", path, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		(resp.StatusCode == http.StatusNotFound && path == "/api/agent/pair"):
		return ErrUnauthorized
	case resp.StatusCode/100 != 2:
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("webapi: %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(out); err != nil {
		return fmt.Errorf("webapi: decode %s: %w", path, err)
	}
	return nil
}
