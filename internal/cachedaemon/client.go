package cachedaemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Client talks to the daemon over its unix socket.
type Client struct {
	socket string
	inst   string
	fetch  *http.Client
	stream *http.Client
}

// StatusError is an error the daemon itself reported (for example an
// upstream failure with nothing cached), as opposed to a failure to reach
// the daemon.
type StatusError struct {
	Code int
	Msg  string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("cache daemon: %d %s", e.Code, strings.TrimSpace(e.Msg))
}

// NewClient returns a Client for the daemon at socket, with a fresh
// instance id.
func NewClient(socket string) *Client {
	var b [6]byte
	_, _ = rand.Read(b[:])
	inst := fmt.Sprintf("%d-%s", os.Getpid(), hex.EncodeToString(b[:]))
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}
	newTransport := func() *http.Transport {
		return &http.Transport{
			DialContext:           dial,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: 0,
		}
	}
	return &Client{
		socket: socket,
		inst:   inst,
		fetch:  &http.Client{Transport: newTransport(), Timeout: 90 * time.Second},
		stream: &http.Client{Transport: newTransport()},
	}
}

// Inst is this client's instance id.
func (c *Client) Inst() string { return c.inst }

func (c *Client) url(path string) string { return "http://gh-dash-cache" + path }

func (c *Client) post(ctx context.Context, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(path), rdr)
	if err != nil {
		return err
	}
	resp, err := c.fetch.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &StatusError{Code: resp.StatusCode, Msg: string(msg)}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Fetch asks the daemon for fr, filling in this client's instance id.
func (c *Client) Fetch(ctx context.Context, fr FetchRequest) (FetchResponse, error) {
	fr.Inst = c.inst
	var res FetchResponse
	err := c.post(ctx, "/v1/fetch", fr, &res)
	return res, err
}

// Invalidate marks everything the daemon holds stale.
func (c *Client) Invalidate(ctx context.Context) error {
	return c.post(ctx, "/v1/invalidate", nil, nil)
}

// Shutdown asks the daemon to exit.
func (c *Client) Shutdown(ctx context.Context) error {
	return c.post(ctx, "/v1/shutdown", nil, nil)
}

// Status returns the daemon's self-report.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/v1/status"), nil)
	if err != nil {
		return st, err
	}
	resp, err := c.fetch.Do(req)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return st, &StatusError{Code: resp.StatusCode}
	}
	return st, json.NewDecoder(resp.Body).Decode(&st)
}

// Events holds the event stream open until it breaks or ctx is done,
// calling onEvent for each push. The open stream also tells the daemon
// this instance is alive; closing it drops the instance's leases.
func (c *Client) Events(ctx context.Context, onEvent func(Event)) error {
	q := url.Values{"inst": {c.inst}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/v1/events?"+q.Encode()), nil)
	if err != nil {
		return err
	}
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &StatusError{Code: resp.StatusCode}
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var ev Event
		if json.Unmarshal(sc.Bytes(), &ev) == nil {
			onEvent(ev)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}
