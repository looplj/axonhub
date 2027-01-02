package server

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/server/realtime"
	"github.com/looplj/axonhub/internal/server/safeguards"
	"github.com/looplj/axonhub/internal/tracing"
)

// MemorySize represents a memory size that can be parsed from human-readable
// strings like "512M", "1.5G", "64K". Supports K, M, G suffixes (case-insensitive,
// optional 'B' suffix e.g. "512MB").
type MemorySize int64

// UnmarshalText implements encoding.TextUnmarshaler for human-readable config values.
func (m *MemorySize) UnmarshalText(text []byte) error {
	s := strings.TrimSpace(string(text))
	if s == "" {
		*m = 0
		return nil
	}

	// Try plain int64 first (e.g. "536870912")
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		if v < 0 {
			return fmt.Errorf("memory size must be non-negative: %q", string(text))
		}
		*m = MemorySize(v)
		return nil
	}

	// Parse human-readable: "512M", "1.5G", "64K", "512MB", "512mb"
	// Uppercase first so optional trailing "B"/"b" is trimmed correctly.
	s = strings.TrimSuffix(strings.ToUpper(s), "B")
	if len(s) < 2 {
		return fmt.Errorf("invalid memory size: %q", string(text))
	}

	suffix := s[len(s)-1]
	numStr := s[:len(s)-1]

	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return fmt.Errorf("invalid memory size number: %q", string(text))
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return fmt.Errorf("invalid memory size number: %q", string(text))
	}
	if val < 0 {
		return fmt.Errorf("memory size must be non-negative: %q", string(text))
	}

	var multiplier float64
	switch suffix {
	case 'K':
		multiplier = 1 << 10
	case 'M':
		multiplier = 1 << 20
	case 'G':
		multiplier = 1 << 30
	default:
		return fmt.Errorf("unknown memory size suffix: %q (use K, M, or G)", string(text))
	}

	scaled := val * multiplier
	// float64(math.MaxInt64) rounds to exactly 2^63, so reject >= to also
	// catch sizes that scale to 2^63 (the first unrepresentable int64 value).
	if scaled >= float64(math.MaxInt64) {
		return fmt.Errorf("memory size overflows int64: %q", string(text))
	}

	*m = MemorySize(int64(scaled))
	return nil
}

type Config struct {
	Host      string `conf:"host" yaml:"host" json:"host"`
	Port      int    `conf:"port" yaml:"port" json:"port"`
	PublicURL string `conf:"public_url" yaml:"public_url" json:"public_url"`
	// TrustedProxies contains the proxy networks allowed to provide the
	// X-Forwarded-For and X-Real-IP headers. An empty list disables proxy header
	// trust and uses the direct TCP peer address.
	TrustedProxies []string      `conf:"trusted_proxies" yaml:"trusted_proxies" json:"trusted_proxies"`
	Name           string        `conf:"name" yaml:"name" json:"name"`
	BasePath       string        `conf:"base_path" yaml:"base_path" json:"base_path"`
	PidFile        string        `conf:"pid_file" yaml:"pid_file" json:"pid_file"`
	ReadTimeout    time.Duration `conf:"read_timeout" yaml:"read_timeout" json:"read_timeout"`

	// RequestTimeout is the maximum duration for processing a request.
	RequestTimeout time.Duration `conf:"request_timeout" yaml:"request_timeout" json:"request_timeout"`

	// LLMRequestTimeout is the total duration limit for non-streaming LLM requests.
	// Zero disables the total request deadline.
	LLMRequestTimeout time.Duration `conf:"llm_request_timeout" yaml:"llm_request_timeout" json:"llm_request_timeout"`

	// LLMStreamRequestTimeout is the total duration limit for streaming LLM requests.
	// Zero disables the streaming total deadline.
	LLMStreamRequestTimeout time.Duration `conf:"llm_stream_request_timeout" yaml:"llm_stream_request_timeout" json:"llm_stream_request_timeout"`

	// LLMStreamIdleTimeout limits time without upstream stream data.
	// Zero disables the stream idle deadline.
	LLMStreamIdleTimeout time.Duration `conf:"llm_stream_idle_timeout" yaml:"llm_stream_idle_timeout" json:"llm_stream_idle_timeout"`

	// PluginFetchTimeout is the total duration limit for plugin UI outbound fetch calls.
	// Zero disables the total fetch deadline.
	PluginFetchTimeout time.Duration `conf:"plugin_fetch_timeout" yaml:"plugin_fetch_timeout" json:"plugin_fetch_timeout"`

	// PluginTaskTimeout is the execution duration limit for plugin onTask background tasks.
	// Zero disables the task execution deadline.
	PluginTaskTimeout time.Duration `conf:"plugin_task_timeout" yaml:"plugin_task_timeout" json:"plugin_task_timeout"`

	Realtime realtime.Config `conf:"realtime" yaml:"realtime" json:"realtime"`

	Safeguards safeguards.Config `conf:"safeguards" yaml:"safeguards" json:"safeguards"`

	SSEKeepAlive SSEKeepAlive `conf:"sse_keep_alive" yaml:"sse_keep_alive" json:"sse_keep_alive"`

	Trace     tracing.Config `conf:"trace" yaml:"trace" json:"trace"`
	Dashboard Dashboard      `conf:"dashboard" yaml:"dashboard" json:"dashboard"`

	Debug            bool            `conf:"debug" yaml:"debug" json:"debug"`
	DisableSSLVerify bool            `conf:"disable_ssl_verify" yaml:"disable_ssl_verify" json:"disable_ssl_verify"`
	CORS             CORS            `conf:"cors" yaml:"cors" json:"cors"`
	API              API             `conf:"api" yaml:"api" json:"api"`
	IPAccessControl  IPAccessControl `conf:"ip_access_control" yaml:"ip_access_control" json:"ip_access_control"`
	Pprof            Pprof           `conf:"pprof" yaml:"pprof" json:"pprof"`

	// MaxMultipartMemory sets the maximum memory for parsing multipart forms (in bytes).
	// This is important for backup restore which uploads large backup files.
	// Default: 32 MB. Increase this if you have large backup files.
	MaxMultipartMemory MemorySize `conf:"max_multipart_memory" yaml:"max_multipart_memory" json:"max_multipart_memory"`
}

type SSEKeepAlive struct {
	Enabled  bool          `conf:"enabled" yaml:"enabled" json:"enabled"`
	Interval time.Duration `conf:"interval" yaml:"interval" json:"interval"`
	// BeforeFirstToken starts heartbeats while the request still waits for the
	// first upstream token. Default: false.
	BeforeFirstToken bool `conf:"before_first_token" yaml:"before_first_token" json:"before_first_token"`
}

// Dashboard holds configuration for the dashboard cache settings.
type Dashboard struct {
	// AllTimeTokenStatsSoftTTL is the duration after which cached all-time token stats
	// are considered stale and will be refreshed asynchronously (stale-while-revalidate).
	// Default: 1 hour
	AllTimeTokenStatsSoftTTL time.Duration `conf:"all_time_token_stats_soft_ttl" yaml:"all_time_token_stats_soft_ttl" json:"all_time_token_stats_soft_ttl"`

	// AllTimeTokenStatsHardTTL is the maximum duration for which cached all-time token stats
	// are considered valid. After this, synchronous refresh is required.
	// Default: 24 hours
	AllTimeTokenStatsHardTTL time.Duration `conf:"all_time_token_stats_hard_ttl" yaml:"all_time_token_stats_hard_ttl" json:"all_time_token_stats_hard_ttl"`
}

type CORS struct {
	Enabled          bool          `conf:"enabled" yaml:"enabled" json:"enabled"`
	AllowedOrigins   []string      `conf:"allowed_origins" yaml:"allowed_origins" json:"allowed_origins"`
	AllowedMethods   []string      `conf:"allowed_methods" yaml:"allowed_methods" json:"allowed_methods"`
	AllowedHeaders   []string      `conf:"allowed_headers" yaml:"allowed_headers" json:"allowed_headers"`
	ExposedHeaders   []string      `conf:"exposed_headers" yaml:"exposed_headers" json:"exposed_headers"`
	AllowCredentials bool          `conf:"allow_credentials" yaml:"allow_credentials" json:"allow_credentials"`
	MaxAge           time.Duration `conf:"max_age" yaml:"max_age" json:"max_age"`
}

type API struct {
	Auth APIAuth `conf:"auth" yaml:"auth" json:"auth"`
}

type APIAuth struct {
	AllowNoAuth bool   `conf:"allow_no_auth" yaml:"allow_no_auth" json:"allow_no_auth"`
	KeyPrefix   string `conf:"key_prefix" yaml:"key_prefix" json:"key_prefix"`
}

type IPAccessControl struct {
	Enabled     bool     `conf:"enabled" yaml:"enabled" json:"enabled"`
	AllowedIPs  []string `conf:"allowed_ips" yaml:"allowed_ips" json:"allowed_ips"`
	RedirectURL string   `conf:"redirect_url" yaml:"redirect_url" json:"redirect_url"`
}

// Unlimited LLM and plugin fetch routes clear this deadline and bound individual downstream writes.
func (c Config) writeTimeout() time.Duration {
	return max(c.RequestTimeout, c.LLMRequestTimeout, c.LLMStreamRequestTimeout, c.PluginFetchTimeout)
}
