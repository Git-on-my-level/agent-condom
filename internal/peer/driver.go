package peer

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	defaultAckTimeout = 30 * time.Second
	peerQueryTimeout  = 2 * time.Second
)

type endpoint struct {
	base   string
	client *http.Client
}

// Client connects only to active remote nodes, with an individual TLS pin
// and connection pool for each destination.
type Client struct {
	local string
	peers map[string]endpoint
}

func NewClient(local string, nodes []config.Node, pins *Pins, identity tls.Certificate) (*Client, error) {
	c := &Client{local: local, peers: make(map[string]endpoint)}
	for _, node := range nodes {
		if node.Name == local || node.Retired {
			continue
		}
		// A peer before enrollment is visible in fleet status as unreachable.
		c.peers[node.Name] = endpoint{}
		if node.Address == "" || node.PublicKey == "" {
			continue
		}
		address := node.Address
		if !strings.Contains(address, "://") {
			address = "https://" + address
		}
		base, err := url.Parse(address)
		if err != nil || base.Scheme != "https" || base.Hostname() == "" ||
			base.User != nil || (base.Path != "" && base.Path != "/") || base.RawQuery != "" ||
			base.ForceQuery || base.Fragment != "" {
			return nil, fmt.Errorf("node %q requires an HTTPS listener address", node.Name)
		}
		tlsConfig, err := pins.ClientTLS(identity, node.Name)
		if err != nil {
			return nil, err
		}
		c.peers[node.Name] = endpoint{
			base: strings.TrimSuffix(base.String(), "/"),
			client: &http.Client{
				Transport: &http.Transport{
					TLSClientConfig:   tlsConfig,
					IdleConnTimeout:   90 * time.Second,
					ForceAttemptHTTP2: true,
				},
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
		}
	}
	return c, nil
}

func (c *Client) CloseIdleConnections() {
	for _, peer := range c.peers {
		if peer.client != nil {
			peer.client.CloseIdleConnections()
		}
	}
}

func (c *Client) names() []string {
	names := make([]string, 0, len(c.peers))
	for name := range c.peers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

type responseError struct {
	status int
}

func (e *responseError) Error() string { return fmt.Sprintf("peer HTTP status %d", e.status) }

func (c *Client) request(ctx context.Context, node, method, path string, input, output any) error {
	peer := c.peers[node]
	if peer.client == nil {
		return fmt.Errorf("peer %q has no configured listener and pin", node)
	}
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return fmt.Errorf("%w: encode peer request: %w", types.ErrPermanent, err)
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, peer.base+path, body)
	if err != nil {
		return err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := peer.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnprocessableEntity {
			var failure struct {
				Error   string   `json:"error"`
				Missing []string `json:"missing"`
			}
			if decodeJSON(io.LimitReader(resp.Body, 4096), &failure) == nil {
				if failure.Error == "bounce" {
					return &types.BounceError{Missing: failure.Missing}
				}
				if failure.Error == "rejected" {
					return fmt.Errorf("%w: %w", types.ErrPermanent, types.ErrRejected)
				}
				if failure.Error == "invalid_answer" || failure.Error == "permanent" {
					return fmt.Errorf("%w: %s", types.ErrPermanent, failure.Error)
				}
			}
		}
		status := &responseError{status: resp.StatusCode}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("%w: %w", types.ErrPermanent, status)
		}
		return status
	}
	return decodeJSON(io.LimitReader(resp.Body, 16<<20), output)
}

// HTTPPeerDriver proxies a single channel to its home. Its optional monitor
// allows a new delivery to advance the chain immediately when the home is deaf.
type HTTPPeerDriver struct {
	client  *Client
	node    string
	channel string
	timeout time.Duration
	monitor *PeerMonitor
}

func NewHTTPPeerDriver(client *Client, channel string, cfg config.ChannelConfig, monitor *PeerMonitor) *HTTPPeerDriver {
	return &HTTPPeerDriver{client: client, node: cfg.Home, channel: channel, timeout: ackTimeout(cfg), monitor: monitor}
}

func ackTimeout(cfg config.ChannelConfig) time.Duration {
	duration, err := time.ParseDuration(cfg.AckTimeout)
	if err != nil || duration <= 0 {
		return defaultAckTimeout
	}
	return duration
}

var _ types.Driver = (*HTTPPeerDriver)(nil)

func (d *HTTPPeerDriver) Deaf() bool {
	return d.monitor != nil && d.monitor.IsDeaf(d.node, d.timeout)
}

func (d *HTTPPeerDriver) Deliver(ctx context.Context, req types.DeliverRequest) (out types.DeliverResponse, err error) {
	if d.Deaf() {
		return out, fmt.Errorf("%w: peer %q is deaf", types.ErrPermanent, d.node)
	}
	if req.AnswerToken != "" {
		req.RenderedPacket = strings.ReplaceAll(req.RenderedPacket, req.AnswerToken, "")
	}
	req.AnswerToken = ""
	// The token field belongs to local driver dispatch only.
	wire := struct {
		types.DeliverRequest
		AnswerToken string `json:"answer_token,omitempty"`
	}{DeliverRequest: req}
	err = d.call(ctx, "deliver", wire, &out)
	return
}

func (d *HTTPPeerDriver) Find(ctx context.Context, req types.FindRequest) (out types.FindResponse, err error) {
	err = d.call(ctx, "find", req, &out)
	return
}

func (d *HTTPPeerDriver) Withdraw(ctx context.Context, req types.WithdrawRequest) error {
	var out types.WithdrawResponse
	if err := d.call(ctx, "withdraw", req, &out); err != nil {
		return err
	}
	if !out.OK {
		return fmt.Errorf("%w: peer did not acknowledge withdrawal", types.ErrUncertain)
	}
	return nil
}

func (d *HTTPPeerDriver) OpenCount(ctx context.Context, req types.OpenCountRequest) (out types.OpenCountResponse, err error) {
	err = d.call(ctx, "open_count", req, &out)
	return
}

func (d *HTTPPeerDriver) Poll(ctx context.Context, req types.PollRequest) (out types.PollResponse, err error) {
	if d.Deaf() {
		return out, nil
	}
	err = d.call(ctx, "poll", req, &out)
	return
}

func (d *HTTPPeerDriver) call(ctx context.Context, verb string, req, out any) error {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	var connected atomic.Bool
	if verb == "deliver" {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		})
	}
	channel := url.PathEscape(d.channel)
	if channel == "." || channel == ".." {
		channel = strings.ReplaceAll(channel, ".", "%2e")
	}
	err := d.client.request(ctx, d.node, http.MethodPost, "/v1/driver/"+channel+"/"+verb, req, out)
	var bounce *types.BounceError
	if err == nil || errors.Is(err, types.ErrPermanent) || errors.As(err, &bounce) {
		return err
	}
	readOnly := verb == "open_count" || verb == "find" || verb == "poll"
	var status *responseError
	if errors.As(err, &status) {
		switch status.status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return fmt.Errorf("%w: %w", types.ErrPermanent, err)
		case http.StatusGatewayTimeout:
			if readOnly {
				return fmt.Errorf("%w: %w", types.ErrTransient, err)
			}
			return fmt.Errorf("%w: %w", types.ErrUncertain, err)
		}
	}
	var network net.Error
	var invalid *invalidResponseError
	// A lost connection after TLS setup can hide an accepted delivery.
	lostResponse := connected.Load() && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET))
	if !readOnly && (lostResponse || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() || errors.As(err, &invalid)) {
		return fmt.Errorf("%w: %w", types.ErrUncertain, err)
	}
	return fmt.Errorf("%w: %w", types.ErrTransient, err)
}

type invalidResponseError struct{ error }

func (e *invalidResponseError) Unwrap() error { return e.error }

func decodeJSON(r io.Reader, dst any) error {
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(dst); err != nil {
		return &invalidResponseError{err}
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected trailing JSON value")
		}
		return &invalidResponseError{err}
	}
	return nil
}
