package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/GramCrewHQ/telegram-mcp/core/mcp"
	"github.com/GramCrewHQ/telegram-mcp/core/store"
)

// Client talks to the owner of a data dir.
type Client struct{ info Info }

// callTimeout bounds one API call after the daemon was found.
const callTimeout = 15 * time.Second

var httpClient = LocalHTTPClient(0) // every call has its own deadline

// LocalHTTPClient is the client for every request that carries a local token.
// It never goes through a proxy and never follows a redirect, so the token
// can't leave this computer. A timeout of 0 means none.
func LocalHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Discover finds the running owner of dir. ErrNotRunning means there is none
// that can be used, so the caller may work standalone (and must TryClaim dir
// before it connects to Telegram or writes to the index). ErrUntrusted and
// ErrUnauthorized mean daemon.json was damaged or forged.
func Discover(ctx context.Context, dir string) (*Client, error) {
	info, err := readInfo(dir)
	if err != nil {
		return nil, err
	}
	if !processAlive(info.PID) {
		return nil, ErrNotRunning
	}
	// A reused pid proves nothing. Only a live owner holds the lock, so a
	// program that took over the old port never gets to see the token.
	if ok, err := held(dir); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrNotRunning
	}
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	c := &Client{info}
	var h health
	switch code, err := c.do(ctx, http.MethodGet, "/health", nil, &h); {
	case code == http.StatusUnauthorized:
		return nil, ErrUnauthorized
	case err != nil:
		return nil, fmt.Errorf("%w: it does not answer (%v)", ErrNotRunning, err)
	case h.PID != info.PID:
		return nil, fmt.Errorf("%w: another program answers at %s", ErrUntrusted, info.Addr)
	}
	return c, nil
}

// do sends one request and decodes a 2xx answer into out (if not nil).
func (c *Client) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.info.Addr+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.info.Token)
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		var f failure
		if json.NewDecoder(io.LimitReader(res.Body, maxBody)).Decode(&f) != nil || f.Error == "" {
			f.Error = "GramCrew answered HTTP " + res.Status
		}
		return res.StatusCode, errors.New(f.Error)
	}
	if out == nil {
		return res.StatusCode, nil
	}
	return res.StatusCode, json.NewDecoder(res.Body).Decode(out)
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, err := c.do(ctx, method, path, in, out)
	return err
}

// PID is the owner's process id.
func (c *Client) PID() int { return c.info.PID }

// Status describes the owner and its accounts.
func (c *Client) Status(ctx context.Context) (out Status, err error) {
	err = c.call(ctx, http.MethodGet, "/v1/status", nil, &out)
	return out, err
}

// Accounts lists the registered accounts.
func (c *Client) Accounts(ctx context.Context) (out []mcp.AccountSummary, err error) {
	err = c.call(ctx, http.MethodGet, "/v1/accounts", nil, &out)
	return out, err
}

// Chats lists the chats of one account (see Backend.Chats).
func (c *Client) Chats(ctx context.Context, account string) (out Chats, err error) {
	err = c.call(ctx, http.MethodGet, chatsPath(account), nil, &out)
	return out, err
}

// SetSelected connects exactly these chats.
func (c *Client) SetSelected(ctx context.Context, account string, ids []int64) error {
	return c.call(ctx, http.MethodPut, chatsPath(account), selection{append([]int64{}, ids...)}, nil)
}

// ErrNoRules means that the owner is too old to change sync rules.
var ErrNoRules = errors.New("the running GramCrew is an older version that can't change rules from here. Update it, or quit it and try again")

// ChangeRules switches single sync rules of one account.
func (c *Client) ChangeRules(ctx context.Context, account string, change store.RuleChange) (out store.SyncRules, err error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	code, err := c.do(ctx, http.MethodPatch, "/v1/rules?"+url.Values{"account": {account}}.Encode(), change, &out)
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		err = ErrNoRules
	}
	return out, err
}

func chatsPath(account string) string {
	return "/v1/chats?" + url.Values{"account": {account}}.Encode()
}

// Activity lists the recent AI tool calls, newest first.
func (c *Client) Activity(ctx context.Context) (out []mcp.Activity, err error) {
	err = c.call(ctx, http.MethodGet, "/v1/activity", nil, &out)
	return out, err
}

// MCP is where to forward MCP requests, and the token for it.
func (c *Client) MCP() (endpoint, token string) {
	return "http://" + c.info.Addr + "/mcp", c.info.Token
}

// yield asks the owner to step aside; stays means it won't.
func (c *Client) yield(ctx context.Context) (stays bool, err error) {
	code, err := c.do(ctx, http.MethodPost, "/v1/yield", nil, nil)
	if code == http.StatusConflict {
		return true, nil
	}
	return false, err
}
