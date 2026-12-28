package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
)

// NotRunningMessage is shown to the AI client when GramCrew can't be reached.
const NotRunningMessage = "GramCrew is not running. Open the GramCrew app or run `gramcrew serve` on this computer and try again."

// Target is an MCP endpoint and the token it expects.
type Target struct {
	Endpoint, Token string
	TokenSaver      *bool // see TokenSaverHeader; nil leaves it to the instance
	FilesClosed     bool  // see OpenAttachmentsHeader; false leaves it to the instance
}

// Resolve finds the GramCrew instance to use. RunProxy asks for the first
// message, and again when the instance it was using is gone.
type Resolve func(ctx context.Context) (Target, error)

// RunProxy bridges newline-delimited JSON-RPC on in/out (stdio transport) to
// a local Streamable HTTP endpoint. It returns when in is exhausted or ctx
// is done.
func RunProxy(ctx context.Context, in io.Reader, out io.Writer, resolve Resolve, client *http.Client) error {
	p := &proxy{resolve: resolve, client: client}
	// Reading blocks until the AI app writes; ctx must end the proxy anyway.
	lines, scanErr := make(chan []byte), make(chan error, 1)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 64*1024), maxBody)
		for sc.Scan() {
			line := bytes.TrimSpace(bytes.Clone(sc.Bytes()))
			if len(line) == 0 {
				continue
			}
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
		scanErr <- sc.Err()
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if !ok {
				select {
				case err := <-scanErr:
					return err
				default:
					return nil
				}
			}
			resp := p.forward(ctx, line)
			if resp == nil {
				continue
			}
			if _, err := out.Write(append(bytes.TrimSpace(resp), '\n')); err != nil {
				return err
			}
		}
	}
}

type proxy struct {
	resolve Resolve
	client  *http.Client
	target  *Target
	session string // echoed back so GramCrew knows which AI is calling
	hello   []byte // the AI's initialize, repeated to every new instance
}

// errGone: the target did not take the request, so it is safe to send it
// again to another one.
var errGone = errors.New("the GramCrew instance is gone")

func (p *proxy) forward(ctx context.Context, line []byte) []byte {
	var probe struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(line, &probe)
	fail := func(msg string) []byte {
		if len(probe.ID) == 0 || string(probe.ID) == "null" {
			return nil
		}
		return errResp(probe.ID, -32000, msg)
	}
	hello := isInitialize(line)
	if hello {
		p.hello = line
	}
	for retried := false; ; retried = true {
		if p.target == nil {
			t, err := p.resolve(ctx)
			if err != nil {
				return fail("GramCrew could not start: " + err.Error())
			}
			p.target, p.session = &t, ""
			if !hello && p.hello != nil {
				_, _ = p.post(ctx, p.hello) // keeps the AI's name in the activity log
			}
		}
		body, err := p.post(ctx, line)
		if err == nil {
			return body
		}
		if errors.Is(err, errGone) {
			p.target = nil
			if !retried {
				continue
			}
		}
		return fail(err.Error())
	}
}

// goneError is errGone with the sentence to show if a retry doesn't help.
type goneError struct{ msg string }

func (e goneError) Error() string        { return e.msg }
func (e goneError) Is(target error) bool { return target == errGone }

func (p *proxy) post(ctx context.Context, line []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.target.Endpoint, bytes.NewReader(line))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+p.target.Token)
	if p.session != "" {
		req.Header.Set(SessionHeader, p.session)
	}
	if on := p.target.TokenSaver; on != nil {
		req.Header.Set(TokenSaverHeader, strconv.FormatBool(*on))
	}
	if p.target.FilesClosed {
		req.Header.Set(OpenAttachmentsHeader, "false")
	}
	res, err := p.client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return nil, goneError{NotRunningMessage}
		}
		return nil, fmt.Errorf("the connection to GramCrew broke, so the result of this call is unknown: %w", err)
	}
	defer res.Body.Close()
	if id := res.Header.Get(SessionHeader); id != "" {
		p.session = id
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 16*maxBody))
	if err != nil {
		return nil, err
	}
	switch {
	case res.StatusCode == http.StatusAccepted:
		return nil, nil
	case res.StatusCode == http.StatusUnauthorized:
		return nil, goneError{"GramCrew rejected the access token. Restart GramCrew and connect your AI again."}
	case res.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("GramCrew returned HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}
