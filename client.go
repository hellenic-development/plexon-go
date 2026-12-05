package plexon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/kataras/httpclient"
)

// DefaultBaseURL is the Plexon server every route of the API lives on.
const DefaultBaseURL = "https://server.plexon.ai"

// DefaultIdleTimeout is how long a stream may stay silent before it is given
// up on. The server writes a keep-alive every 10 seconds while a call runs,
// so a longer silence means the connection is gone.
const DefaultIdleTimeout = 45 * time.Second

// Version is the version of this module as the build that uses it recorded
// it, such as "v0.0.1", or "dev" when the build does not say (the module's
// own tests, a replace directive). It is sent in the User-Agent header.
var Version = moduleVersion()

const modulePath = "github.com/hellenic-development/plexon-go"

func moduleVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return versionFrom(info.Deps)
	}
	return "dev"
}

// versionFrom finds this module among a build's dependencies.
func versionFrom(deps []*debug.Module) string {
	for _, dep := range deps {
		if dep.Path == modulePath && dep.Replace == nil && dep.Version != "" && dep.Version != "(devel)" {
			return dep.Version
		}
	}
	return "dev"
}

const (
	companyKeyPrefix = "plx_c_"
	userKeyPrefix    = "plx_u_"
)

// keyKind is what the key's prefix says about it.
type keyKind int

const (
	keyUnknown keyKind = iota
	keyCompany
	keyUser
)

// ErrWrongKey is returned, before any request is sent, when a call needs the
// other kind of key: an account by handle or a money route with a user key,
// or an account's own history with a company key.
var ErrWrongKey = errors.New("plexon: this call needs the other kind of key")

// Client talks to the Plexon API with one key. It is safe for concurrent use.
//
// A company key (plx_c_...) reaches the model routes through [Client.Account]
// and the money routes through the Client's own methods. A user key
// (plx_u_...) reaches the model routes through [Client.Self].
//
// Requests go through [github.com/kataras/httpclient], so its options
// (debug output, rate limits, a transport of your own) apply here too: see
// [WithHTTPOptions].
type Client struct {
	key  string
	kind keyKind
	hc   *httpclient.Client
	idle time.Duration

	toolsMu      sync.Mutex
	tools        []HostedTool
	toolsExpires time.Time
}

// config is what the options set before the client is built.
type config struct {
	base string
	ua   string
	idle time.Duration
	hc   *http.Client
	http []httpclient.Option
}

// Option changes how a [Client] is built.
type Option func(*config)

// WithBaseURL points the client at another server, such as a local one.
func WithBaseURL(base string) Option {
	return func(c *config) {
		if base = strings.TrimRight(strings.TrimSpace(base), "/"); base != "" {
			c.base = base
		}
	}
}

// WithHTTPClient sets the underlying *http.Client. Leave its Timeout at zero:
// a clip or a song runs for minutes, and a whole-request timeout would cut a
// call that is still charged. Bound a call with its context instead.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *config) { c.hc = hc }
}

// WithHTTPOptions passes options to the underlying httpclient.Client, after
// the library's own. Useful ones are httpclient.Debug, httpclient.RateLimit
// and httpclient.Transport.
//
// Three need care. httpclient.Timeout bounds the whole request, stream
// included, so it cuts long calls that are still charged.
//
// httpclient.Retry repeats a request the server answered with 429, 502, 503
// or 504, whatever its method, and that includes a paid POST. Plexon itself
// can answer 502, 503 or 504 for a chat call that was already charged
// ([Error.Charged]), a gateway can answer 502 or 504 for a call that did run,
// and some 429s (a daily limit, a model that is unavailable) will not pass on
// a repeat. If you set a
// policy, give it a RetryOn that keeps to GET, and never set
// RetryNonIdempotent: it resends a paid call whose answer was lost. The
// library sets no retry policy of its own.
//
// httpclient.Debug prints request and response bodies: the answer to
// creating a user key holds that key, and the request of
// [Client.ImportOpenAIVectorStore] holds your OpenAI key. Keep debug output
// out of shared logs.
func WithHTTPOptions(opts ...httpclient.Option) Option {
	return func(c *config) { c.http = append(c.http, opts...) }
}

// WithUserAgent adds your application's name in front of the library's own.
func WithUserAgent(ua string) Option {
	return func(c *config) {
		if ua = strings.TrimSpace(ua); ua != "" {
			c.ua = ua + " " + c.ua
		}
	}
}

// WithIdleTimeout sets how long a stream may stay silent. Zero or less turns
// the check off. Keep it above 10 seconds, the server's keep-alive interval.
func WithIdleTimeout(d time.Duration) Option {
	return func(c *config) { c.idle = d }
}

// New returns a client for the key. The key is a company key (plx_c_...) or
// a user key (plx_u_...).
func New(key string, opts ...Option) *Client {
	key = strings.TrimSpace(key)
	cfg := config{base: DefaultBaseURL, ua: "plexon-go/" + Version, idle: DefaultIdleTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	c := &Client{key: key, idle: cfg.idle}
	switch {
	case strings.HasPrefix(key, companyKeyPrefix):
		c.kind = keyCompany
	case strings.HasPrefix(key, userKeyPrefix):
		c.kind = keyUser
	}
	hopts := []httpclient.Option{
		httpclient.BaseURL(cfg.base),
		httpclient.PersistentRequestOptions(
			httpclient.RequestAuthorizationBearer(key),
			httpclient.RequestHeader(true, "User-Agent", cfg.ua),
		),
		// Debug output must never print the key.
		httpclient.RedactHeaders("Authorization"),
	}
	if cfg.hc != nil {
		hopts = append(hopts, func(h *httpclient.Client) { h.HTTPClient = cfg.hc })
	}
	c.hc = httpclient.New(append(hopts, cfg.http...)...)
	return c
}

// request is one HTTP call. Body is sent as JSON; upload is a multipart form
// sent in its place.
type request struct {
	method string
	path   string
	query  url.Values
	header http.Header
	body   any
	upload *httpclient.Uploader
	stream bool
}

// send performs the request and answers the response of a 2xx status. Any
// other status is read and returned as an [*Error]. The caller closes the
// body.
func (c *Client) send(ctx context.Context, r request) (*http.Response, error) {
	if c.key == "" {
		return nil, errors.New("plexon: no key was given to New")
	}
	accept := "application/json"
	if r.stream {
		accept = "text/event-stream, application/json"
	}
	opts := []httpclient.RequestOption{httpclient.RequestHeader(true, "Accept", accept)}
	for k, vs := range r.header {
		opts = append(opts, httpclient.RequestHeader(true, k, vs...))
	}
	if len(r.query) > 0 {
		opts = append(opts, httpclient.RequestQuery(r.query))
	}
	var (
		resp *http.Response
		err  error
	)
	switch {
	case r.upload != nil:
		resp, err = r.upload.Upload(ctx, r.method, r.path, opts...)
	case r.body != nil:
		resp, err = c.hc.JSON(ctx, r.method, r.path, r.body, opts...)
	default:
		resp, err = c.hc.Do(ctx, r.method, r.path, nil, opts...)
	}
	if err != nil {
		return nil, fmt.Errorf("plexon: %s %s: %w", r.method, r.path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		return nil, errorFromResponse(resp)
	}
	return resp, nil
}

// maxJSONBody bounds a plain answer. The largest is a reading returned whole
// as base64, a few megabytes; this leaves room and still stops a runaway body.
const maxJSONBody = 256 << 20

// call performs the request and decodes a JSON answer into out, which may be
// nil for an answer with no body. It answers the response headers.
func (c *Client) call(ctx context.Context, r request, out any) (http.Header, error) {
	resp, err := c.send(ctx, r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return resp.Header, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody))
	if err != nil {
		return nil, fmt.Errorf("plexon: read %s: %w", r.path, err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return nil, fmt.Errorf("plexon: decode %s: %w", r.path, err)
	}
	return resp.Header, nil
}

// marketplaces reads the X-Plexon-Marketplaces header: nil when the server
// sent none, an empty list when it sent an empty one.
func marketplaces(h http.Header) []string {
	vs, ok := h[http.CanonicalHeaderKey("X-Plexon-Marketplaces")]
	if !ok {
		return nil
	}
	out := []string{}
	for _, v := range vs {
		for s := range strings.SplitSeq(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}
