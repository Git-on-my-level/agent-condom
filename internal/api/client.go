package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type Client struct {
	base string
	// asks is the collection that Submit and Get use.
	asks  string
	token string
	http  *http.Client
}

// NewClient uses the configured listen_local address directly. Proxy and
// redirect handling are disabled so envelopes and answer tokens stay local.
func NewClient(address string) (*Client, error) {
	address, err := localAddress(address)
	if err != nil {
		return nil, err
	}
	return newClient("http://" + address), nil
}

// NewURLClient reaches a node through a URL. The node API has no login, so
// plain HTTP is limited to loopback (the node itself or a tunnel to it) and
// anything else must be an HTTPS proxy that controls access.
func NewURLClient(raw string) (*Client, error) {
	target, err := url.Parse(raw)
	if err != nil || target.User != nil || target.RawQuery != "" || target.ForceQuery || target.Fragment != "" {
		return nil, errors.New("node URL must be http://127.0.0.1:PORT or https://HOST, without credentials or a query")
	}
	switch target.Scheme {
	case "http":
		if _, err := localAddress(target.Host); err != nil || target.Host == "" {
			return nil, errors.New("http node URLs must be 127.0.0.1 with a port; use https for other hosts")
		}
	case "https":
		if target.Hostname() == "" {
			return nil, errors.New("node URL has no host")
		}
	default:
		return nil, errors.New("node URL must start with http:// or https://")
	}
	return newClient(target.Scheme + "://" + target.Host + strings.TrimRight(target.EscapedPath(), "/")), nil
}

func newClient(base string) *Client {
	return &Client{
		base: base,
		asks: "/v1/escalations",
		http: &http.Client{
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
				ResponseHeaderTimeout: 35 * time.Second,
				IdleConnTimeout:       30 * time.Second,
			},
			Timeout:       40 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

var errPublicHTTP = errors.New("refusing to send a bearer token over plain http to a public address; use https")

// NewIntakeClient reaches another node's HTTP intake listener, which serves
// only Submit and Get. Plain HTTP is limited to private networks, checked on
// the address actually dialed so a DNS name cannot lead the token elsewhere.
func NewIntakeClient(raw, token string) (*Client, error) {
	target, err := url.Parse(raw)
	if err != nil || target.Hostname() == "" || target.User != nil || target.RawQuery != "" || target.ForceQuery || target.Fragment != "" ||
		(target.Scheme != "http" && target.Scheme != "https") {
		return nil, errors.New("intake URL must be http://HOST:PORT or https://HOST, without credentials or a query")
	}
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("intake token must be nonempty and contain no whitespace")
	}
	client := newClient(target.Scheme + "://" + target.Host + strings.TrimRight(target.EscapedPath(), "/"))
	client.asks, client.token = "/v1/ask", token
	if target.Scheme == "http" {
		if ip, err := netip.ParseAddr(target.Hostname()); err == nil && !privateAddress(ip) {
			return nil, errPublicHTTP
		}
		dialer := &net.Dialer{Timeout: 2 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			if remote, err := netip.ParseAddrPort(address); err != nil || !privateAddress(remote.Addr()) {
				return errPublicHTTP
			}
			return nil
		}}
		client.http.Transport.(*http.Transport).DialContext = dialer.DialContext
	}
	return client, nil
}

// sharedAddresses is the carrier-grade NAT range that overlay networks use.
var sharedAddresses = netip.MustParsePrefix("100.64.0.0/10")

func privateAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedAddresses.Contains(ip)
}

type HTTPError struct {
	StatusCode int
	Message    string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("node API HTTP %d: %s", e.StatusCode, e.Message)
}

func (e *HTTPError) Is(target error) bool {
	switch target {
	case ErrInvalid:
		return e.StatusCode == http.StatusBadRequest
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound
	case ErrForbidden:
		return e.StatusCode == http.StatusForbidden
	case ErrConflict:
		return e.StatusCode == http.StatusConflict
	case ErrIdempotencyConflict:
		return e.StatusCode == http.StatusConflict && e.Message == ErrIdempotencyConflict.Error()
	case types.ErrEnvelopeTooLarge:
		return e.StatusCode == http.StatusRequestEntityTooLarge
	}
	return false
}

func (c *Client) Submit(ctx context.Context, envelope types.Envelope) (types.Escalation, bool, error) {
	result, status, err := request[intakeResult](ctx, c, http.MethodPost, c.asks, envelope)
	return result.Escalation, status == http.StatusCreated || result.Created, err
}

func escapePathSegment(segment string) string {
	escaped := url.PathEscape(segment)
	if escaped == "." || escaped == ".." {
		escaped = strings.ReplaceAll(escaped, ".", "%2e")
	}
	return escaped
}

func (c *Client) Get(ctx context.Context, id string, wait time.Duration) (types.Escalation, error) {
	path := c.asks + "/" + escapePathSegment(id)
	if wait > 0 {
		path += "?wait=" + strconv.FormatFloat(min(wait, MaxWait).Seconds(), 'f', -1, 64)
	}
	return get[types.Escalation](ctx, c, path)
}

func (c *Client) Reply(ctx context.Context, id string, req ReplyRequest) error {
	return c.action(ctx, "/v1/escalations/"+escapePathSegment(id)+"/reply", req)
}

func (c *Client) Withdraw(ctx context.Context, id string) error {
	return c.WithdrawWithReason(ctx, id, "")
}

func (c *Client) WithdrawWithReason(ctx context.Context, id, reason string) error {
	return c.action(ctx, "/v1/escalations/"+escapePathSegment(id)+"/withdraw", WithdrawRequest{Reason: reason})
}

func (c *Client) Decide(ctx context.Context, req DecideRequest) (DecideResult, error) {
	return post[DecideResult](ctx, c, "/v1/decide", req)
}

func (c *Client) ListRules(ctx context.Context) ([]types.Precedent, error) {
	return get[[]types.Precedent](ctx, c, "/v1/rules")
}

func (c *Client) AddRule(ctx context.Context, req AddRuleRequest) (types.Precedent, error) {
	return post[types.Precedent](ctx, c, "/v1/rules", req)
}

func (c *Client) ExpireRule(ctx context.Context, id string) error {
	return c.action(ctx, "/v1/rules/"+escapePathSegment(id)+"/expire", nil)
}

func (c *Client) Report(ctx context.Context, date string) (Report, error) {
	return get[Report](ctx, c, "/v1/report?date="+url.QueryEscape(date))
}

func (c *Client) Status(ctx context.Context) (types.PeerStatus, error) {
	return get[types.PeerStatus](ctx, c, "/v1/status")
}

func (c *Client) Health(ctx context.Context) (Health, error) {
	return get[Health](ctx, c, "/healthz")
}

func (c *Client) SetMode(ctx context.Context, project, mode string) error {
	return c.action(ctx, "/v1/mode/"+escapePathSegment(project), ModeRequest{Mode: mode})
}

func (c *Client) RetryCallback(ctx context.Context, id string) error {
	return c.action(ctx, "/v1/callbacks/"+escapePathSegment(id)+"/retry", nil)
}

func (c *Client) DropCallback(ctx context.Context, id string) error {
	return c.action(ctx, "/v1/callbacks/"+escapePathSegment(id)+"/drop", nil)
}

func (c *Client) action(ctx context.Context, path string, body any) error {
	_, err := post[Health](ctx, c, path, body)
	return err
}

func get[T any](ctx context.Context, c *Client, path string) (T, error) {
	value, _, err := request[T](ctx, c, http.MethodGet, path, nil)
	return value, err
}

func post[T any](ctx context.Context, c *Client, path string, body any) (T, error) {
	value, _, err := request[T](ctx, c, http.MethodPost, path, body)
	return value, err
}

func request[T any](ctx context.Context, c *Client, method, path string, body any) (T, int, error) {
	var value T
	var reader io.Reader
	if body != nil {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(body); err != nil {
			return value, 0, err
		}
		reader = bytes.NewReader(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return value, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		var op *net.OpError
		if ctx.Err() == nil && !errors.Is(err, errPublicHTTP) && errors.As(err, &op) && op.Op == "dial" {
			err = fmt.Errorf("%w: %w", ErrUnreachable, err)
		}
		return value, 0, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var failure errorBody
		if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&failure); err != nil || failure.Error == "" {
			failure.Error = http.StatusText(res.StatusCode)
		}
		return value, res.StatusCode, &HTTPError{StatusCode: res.StatusCode, Message: failure.Error}
	}
	err = json.NewDecoder(res.Body).Decode(&value)
	return value, res.StatusCode, err
}
