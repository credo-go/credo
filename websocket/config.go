package websocket

import (
	"fmt"
	"log/slog"
	"slices"

	coderwebsocket "github.com/coder/websocket"
)

const (
	defaultReadLimit                     int64 = 32 << 10
	defaultNoContextCompressionThreshold       = 512
	defaultContextCompressionThreshold         = 128
)

// Config configures a WebSocket Server. Its zero value is secure: browser
// origins must be same-origin, compression is disabled, subprotocols are
// optional, and each message is limited to 32 KiB.
type Config struct {
	// AllowedOrigins adds exact or one-left-label wildcard browser origins to
	// the same-origin default, for example "https://app.example.com" or
	// "https://*.example.com".
	AllowedOrigins []string
	// Subprotocols lists supported protocols in server preference order.
	Subprotocols []string
	// RequireSubprotocol rejects clients that do not offer a subprotocol.
	RequireSubprotocol bool
	// ReadLimit is the maximum bytes in one message. Zero uses 32 KiB; negative
	// values are invalid. There is no public unlimited setting.
	ReadLimit int64
	// CompressionMode controls per-message deflate negotiation.
	CompressionMode CompressionMode
	// CompressionThreshold is the minimum message size to compress. Zero uses
	// the selected mode's default; it is ignored when compression is disabled.
	CompressionThreshold int
	// InsecureSkipOriginCheck disables browser origin authorization. It is a
	// CSRF footgun and cannot be combined with AllowedOrigins.
	InsecureSkipOriginCheck bool
	// Logger is the server's own logger. When set, every log the server
	// writes goes to it, with module=websocket; each connection log carries
	// connection_id, and request_id when the request ID feature is active.
	// When nil, the server's own records go to the App's logger, scoped to
	// the server's component, and a connection's records go to a logger a
	// middleware attached to the upgrade request with
	// [credo.Context.SetLogger], else to the server's. Either way they carry
	// module=websocket and connection_id and are written with the upgrade
	// request's values, so a logger derived from the App's adds the
	// request's request_id and attributes; an attached logger carries no
	// component.
	Logger *slog.Logger
}

type resolvedConfig struct {
	origins              originPolicy
	subprotocols         []string
	requireSubprotocol   bool
	readLimit            int64
	compressionMode      coderwebsocket.CompressionMode
	compressionThreshold int
	logger               *slog.Logger
}

// resolveServerConfig validates a Config and fills in defaults. It is the
// websocket counterpart of the middleware package's generic resolveConfig but
// has a different shape (it can fail), hence the distinct name.
func resolveServerConfig(cfg Config) (resolvedConfig, error) {
	if cfg.ReadLimit < 0 {
		return resolvedConfig{}, fmt.Errorf("ReadLimit must not be negative: %d", cfg.ReadLimit)
	}
	readLimit := cfg.ReadLimit
	if readLimit == 0 {
		readLimit = defaultReadLimit
	}

	compressionMode, err := compressionModeToUpstream(cfg.CompressionMode)
	if err != nil {
		return resolvedConfig{}, err
	}
	if cfg.CompressionThreshold < 0 {
		return resolvedConfig{}, fmt.Errorf(
			"CompressionThreshold must not be negative: %d",
			cfg.CompressionThreshold,
		)
	}
	compressionThreshold := cfg.CompressionThreshold
	switch cfg.CompressionMode {
	case CompressionDisabled:
		compressionThreshold = 0
	case CompressionNoContextTakeover:
		if compressionThreshold == 0 {
			compressionThreshold = defaultNoContextCompressionThreshold
		}
	case CompressionContextTakeover:
		if compressionThreshold == 0 {
			compressionThreshold = defaultContextCompressionThreshold
		}
	}

	subprotocols, err := validateSubprotocols(cfg.Subprotocols, cfg.RequireSubprotocol)
	if err != nil {
		return resolvedConfig{}, err
	}
	origins, err := compileOriginPolicy(cfg.AllowedOrigins, cfg.InsecureSkipOriginCheck)
	if err != nil {
		return resolvedConfig{}, err
	}

	return resolvedConfig{
		origins:              origins,
		subprotocols:         subprotocols,
		requireSubprotocol:   cfg.RequireSubprotocol,
		readLimit:            readLimit,
		compressionMode:      compressionMode,
		compressionThreshold: compressionThreshold,
		logger:               cfg.Logger,
	}, nil
}

func compressionModeToUpstream(mode CompressionMode) (coderwebsocket.CompressionMode, error) {
	switch mode {
	case CompressionDisabled:
		return coderwebsocket.CompressionDisabled, nil
	case CompressionNoContextTakeover:
		return coderwebsocket.CompressionNoContextTakeover, nil
	case CompressionContextTakeover:
		return coderwebsocket.CompressionContextTakeover, nil
	default:
		return 0, fmt.Errorf("unknown CompressionMode %d", mode)
	}
}

func (cfg resolvedConfig) acceptOptions() *coderwebsocket.AcceptOptions {
	return &coderwebsocket.AcceptOptions{
		Subprotocols:         slices.Clone(cfg.subprotocols),
		InsecureSkipVerify:   true,
		CompressionMode:      cfg.compressionMode,
		CompressionThreshold: cfg.compressionThreshold,
	}
}
