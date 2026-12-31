package envconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Host returns the scheme and host. Host can be configured via the OLLAMA_HOST environment variable.
// Default is scheme "http" and host "127.0.0.1:11434"
func Host() *url.URL {
	defaultPort := "11434"

	s := strings.TrimSpace(Var("OLLAMA_HOST"))
	scheme, hostport, ok := strings.Cut(s, "://")
	switch {
	case !ok:
		scheme, hostport = "http", s
		if s == "ollama.com" {
			scheme, hostport = "https", "ollama.com:443"
		}
	case scheme == "http":
		defaultPort = "80"
	case scheme == "https":
		defaultPort = "443"
	}

	hostport, path, _ := strings.Cut(hostport, "/")
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = "127.0.0.1", defaultPort
		if ip := net.ParseIP(strings.Trim(hostport, "[]")); ip != nil {
			host = ip.String()
		} else if hostport != "" {
			host = hostport
		}
	}

	if n, err := strconv.ParseInt(port, 10, 32); err != nil || n > 65535 || n < 0 {
		slog.Warn("invalid port, using default", "port", port, "default", defaultPort)
		port = defaultPort
	}

	return &url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(host, port),
		Path:   path,
	}
}

// ConnectableHost returns Host() with unspecified bind addresses (0.0.0.0, ::)
// replaced by the corresponding loopback address (127.0.0.1, ::1).
// Unspecified addresses are valid for binding a server socket but not for
// connecting as a client, which fails on Windows.
func ConnectableHost() *url.URL {
	u := Host()
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return u
	}

	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if ip.To4() != nil {
			host = "127.0.0.1"
		} else {
			host = "::1"
		}
		u.Host = net.JoinHostPort(host, port)
	}

	return u
}

// AllowedOrigins returns a list of allowed origins. AllowedOrigins can be configured via the OLLAMA_ORIGINS environment variable.
func AllowedOrigins() (origins []string) {
	if s := Var("OLLAMA_ORIGINS"); s != "" {
		origins = strings.Split(s, ",")
	}

	for _, origin := range []string{"localhost", "127.0.0.1", "0.0.0.0"} {
		origins = append(origins,
			fmt.Sprintf("http://%s", origin),
			fmt.Sprintf("https://%s", origin),
			fmt.Sprintf("http://%s", net.JoinHostPort(origin, "*")),
			fmt.Sprintf("https://%s", net.JoinHostPort(origin, "*")),
		)
	}

	origins = append(origins,
		"app://*",
		"file://*",
		"tauri://*",
		"vscode-webview://*",
		"vscode-file://*",
	)

	return origins
}

// Models returns the path to the models directory. Models directory can be configured via the OLLAMA_MODELS environment variable.
// Default is $HOME/.ollama/models
func Models() string {
	if s := Var("OLLAMA_MODELS"); s != "" {
		return s
	}

	home, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}

	return filepath.Join(home, ".ollama", "models")
}

// KeepAlive returns the duration that models stay loaded in memory. KeepAlive can be configured via the OLLAMA_KEEP_ALIVE environment variable.
// Negative values are treated as infinite. Zero is treated as no keep alive.
// Default is 5 minutes.
func KeepAlive() (keepAlive time.Duration) {
	keepAlive = 5 * time.Minute
	if s := Var("OLLAMA_KEEP_ALIVE"); s != "" {
		if d, err := time.ParseDuration(s); err == nil {
			keepAlive = d
		} else if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			keepAlive = time.Duration(n) * time.Second
		}
	}

	if keepAlive < 0 {
		return time.Duration(math.MaxInt64)
	}

	return keepAlive
}

// LoadTimeout returns the duration for stall detection during model loads. LoadTimeout can be configured via the OLLAMA_LOAD_TIMEOUT environment variable.
// Zero or Negative values are treated as infinite.
// Default is 5 minutes.
func LoadTimeout() (loadTimeout time.Duration) {
	loadTimeout = 5 * time.Minute
	if s := Var("OLLAMA_LOAD_TIMEOUT"); s != "" {
		if d, err := time.ParseDuration(s); err == nil {
			loadTimeout = d
		} else if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			loadTimeout = time.Duration(n) * time.Second
		}
	}

	if loadTimeout <= 0 {
		return time.Duration(math.MaxInt64)
	}

	return loadTimeout
}

func Remotes() []string {
	var r []string
	raw := strings.TrimSpace(Var("OLLAMA_REMOTES"))
	if raw == "" {
		r = []string{"ollama.com"}
	} else {
		r = strings.Split(raw, ",")
	}
	return r
}

// BoolWithDefault returns a reader for a boolean env var with an explicit
// default. Uses Go's strconv.ParseBool grammar (case-insensitive after
// trimming spaces):
//
//	true:  1, t, true
//	false: 0, f, false, off
//
// Note: "on"/"yes" are NOT accepted by ParseBool and yield the default.
// Empty value means unset and also yields the default. An invalid value
// never silently enables a feature: it falls back to defaultValue.
func BoolWithDefault(k string) func(defaultValue bool) bool {
	return func(defaultValue bool) bool {
		s := Var(k)
		if s == "" {
			return defaultValue
		}
		b, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(s)))
		if err != nil {
			return defaultValue
		}
		return b
	}
}

func Bool(k string) func() bool {
	withDefault := BoolWithDefault(k)
	return func() bool {
		return withDefault(false)
	}
}

// LogLevel returns the log level for the application.
// Values are 0 or false INFO (Default), 1 or true DEBUG, 2 TRACE
func LogLevel() slog.Level {
	level := slog.LevelInfo
	if s := Var("OLLAMA_DEBUG"); s != "" {
		if b, _ := strconv.ParseBool(s); b {
			level = slog.LevelDebug
		} else if i, _ := strconv.ParseInt(s, 10, 64); i != 0 {
			level = slog.Level(i * -4)
		}
	}

	return level
}

var (
	// FlashAttention enables the experimental flash attention feature.
	FlashAttention = BoolWithDefault("OLLAMA_FLASH_ATTENTION")
	// GoTemplate enables Modelfile TEMPLATE rendering when a model has one.
	GoTemplate = BoolWithDefault("OLLAMA_GO_TEMPLATE")
	// DebugLogRequests logs inference requests to disk for replay/debugging.
	DebugLogRequests = Bool("OLLAMA_DEBUG_LOG_REQUESTS")
	// KvCacheType is the quantization type for the K/V cache.
	KvCacheType = String("OLLAMA_KV_CACHE_TYPE")
	// EngramEmbedLazyMode enables on-demand reading of engram/PLE tensors
	// (per-layer token embeddings) from disk instead of loading them fully
	// into RAM/VRAM: llama-server gets --lazy-mode on (no -ot override: a user
	// tensor override makes llama.cpp --fit abort and OOM, #27872).
	// Off unless set to 1/t/true (ParseBool grammar, case-insensitive);
	// 0/f/false/off disable; invalid values fall back to off.
	EngramEmbedLazyMode = Bool("OLLAMA_ENGRAM_EMBED_LAZY_MODE_ENABLED")
	// SwaFull makes llama-server keep the full-size sliding-window-attention
	// cache instead of a truncated one (--swa-full). Workaround for ggml-org/
	// llama.cpp#21831: with SWA models, reusing a KV cache after abrupt history
	// changes can silently re-process / mis-simulate and stall the server;
	// --swa-full keeps prompt-cache reuse on long vision runs stable.
	// Vision/multimodal models only (text-only models keep the small cache).
	// Costs extra RAM. Off unless set to 1/t/true
	// (ParseBool grammar, case-insensitive); 0/f/false/off disable; invalid
	// values fall back to off.
	SwaFull = Bool("OLLAMA_SWA_FULL")
	// KvCacheDir selects the MLX persistent conversation-cache directory.
	KvCacheDir = String("OLLAMA_KV_CACHE_DIR")
	// KvCacheSize overrides its automatic disk capacity in bytes; zero disables it.
	// (Upstream renamed this to OLLAMA_KV_CACHE_DISK_SIZE; we keep our name.)
	KvCacheSize = String("OLLAMA_KV_CACHE_SIZE")
	// KvCacheDiskSize sets bytes or a percentage of total disk capacity; zero disables persistence.
	KvCacheDiskSize = String("OLLAMA_KV_CACHE_DISK_SIZE")
	// KvCacheDiskTTL bounds how long an unused disk checkpoint is retained.
	KvCacheDiskTTL = String("OLLAMA_KV_CACHE_DISK_TTL")
	// KvCachePolicy selects balanced, lean or warm idle-memory retention.
	KvCachePolicy = String("OLLAMA_KV_CACHE_POLICY")
	// NoHistory disables readline history.
	NoHistory = Bool("OLLAMA_NOHISTORY")
	// NoPrune disables automatic model-blob and KV-cache cleanup.
	NoPrune = Bool("OLLAMA_NOPRUNE")
	// SchedSpread allows scheduling models across all GPUs.
	SchedSpread = Bool("OLLAMA_SCHED_SPREAD")
	// ContextLength sets the default context length
	ContextLength = Uint("OLLAMA_CONTEXT_LENGTH", 0)
	// Auth enables authentication between the Ollama client and server
	UseAuth = Bool("OLLAMA_AUTH")
	// EnableVulkan controls Vulkan backend discovery.
	EnableVulkan = BoolWithDefault("OLLAMA_VULKAN")
	// EnableIntegratedGPU controls whether integrated GPUs may be selected.
	EnableIntegratedGPU = BoolWithDefault("OLLAMA_IGPU_ENABLE")
	// NoCloudEnv checks the OLLAMA_NO_CLOUD environment variable.
	NoCloudEnv = Bool("OLLAMA_NO_CLOUD")
	// CreateRemote forces model creation through the server API even when the server is local.
	CreateRemote = Bool("OLLAMA_CREATE_REMOTE")
)

func String(s string) func() string {
	return func() string {
		return Var(s)
	}
}

var (
	LLMLibrary = String("OLLAMA_LLM_LIBRARY")
	Editor     = String("OLLAMA_EDITOR")

	// LAMADefaultModel is the default model name for the `lama` launcher binary.
	LAMADefaultModel = String("LAMA_MODEL")

	CudaVisibleDevices    = String("CUDA_VISIBLE_DEVICES")
	HipVisibleDevices     = String("HIP_VISIBLE_DEVICES")
	RocrVisibleDevices    = String("ROCR_VISIBLE_DEVICES")
	VkVisibleDevices      = String("GGML_VK_VISIBLE_DEVICES")
	GpuDeviceOrdinal      = String("GPU_DEVICE_ORDINAL")
	HsaOverrideGfxVersion = String("HSA_OVERRIDE_GFX_VERSION")
)

// BeeBrain is the single global source for the model the `bee` sub-agent brain
// runs on and that the delegate tool spawns by default. It reads BEE_AGENT_MODEL
// from the environment (process env > ~/.ollama/env > /etc/ollama/env).
// The variable is REQUIRED — there is no built-in fallback; when unset this
// returns "" and the caller must fail with a clear error.
// By design this is a SEPARATE variable from LAMADefaultModel (the lama launcher
// binary) — the two defaults are independent of each other.
func BeeBrain() string {
	return Var("BEE_AGENT_MODEL")
}

func Uint(key string, defaultValue uint) func() uint {
	return func() uint {
		if s := Var(key); s != "" {
			if n, err := strconv.ParseUint(s, 10, 64); err != nil {
				slog.Warn("invalid environment variable, using default", "key", key, "value", s, "default", defaultValue)
			} else {
				return uint(n)
			}
		}

		return defaultValue
	}
}

var (
	// NumParallel sets the number of parallel model requests. Zero selects the backend default. NumParallel can be configured via the OLLAMA_NUM_PARALLEL environment variable.
	NumParallel = Uint("OLLAMA_NUM_PARALLEL", 0)
	// MaxRunners sets the maximum number of loaded models. MaxRunners can be configured via the OLLAMA_MAX_LOADED_MODELS environment variable.
	MaxRunners = Uint("OLLAMA_MAX_LOADED_MODELS", 0)
	// MaxQueue sets the maximum number of queued requests. MaxQueue can be configured via the OLLAMA_MAX_QUEUE environment variable.
	MaxQueue = Uint("OLLAMA_MAX_QUEUE", 512)
	// MaxTransferStreams caps the number of simultaneous body-bearing
	// transfers during safetensors model pulls/pushes, keeping slower
	// networks from being saturated. Tune higher for fast networks. Has
	// no effect on GGUF transfers, which use the legacy upload/download
	// paths.
	MaxTransferStreams = Uint("OLLAMA_MAX_TRANSFER_STREAMS", 4)
	// MaxHistoryImages caps how many image-bearing messages in the agent run
	// history keep their images (image flood guard, incident 2026-12-09):
	// older ones lose Images and get a '[image removed from history]' marker,
	// so llama.cpp mtmd never re-encodes dozens of stale screenshots after a
	// cache miss. 0 disables pruning entirely (escape hatch).
	MaxHistoryImages = Uint("OLLAMA_AGENT_MAX_HISTORY_IMAGES", 8)
	// EstImageTokens is how many vision tokens ONE attached image counts as in
	// the compactor's token estimate (incident 2026-12-10: the estimator used
	// to ignore images entirely, so a 57k-token text estimate hid a real
	// ~104k prompt and auto-compaction never fired before multi-minute
	// re-encode stalls). The value is a conservative default; per-model tuning
	// belongs here. 0 disables image accounting (escape hatch).
	EstImageTokens = Uint("OLLAMA_AGENT_EST_IMAGE_TOKENS", 512)
	// CompactAtTokens is an absolute prompt-size ceiling (tokens) for
	// auto-compaction. When > 0 it CLAMPS the compaction threshold: compaction
	// fires once the estimate OR the real PromptEvalCount reaches
	// min(tier*contextWindow, ceiling). The window-derived fraction can sit far
	// above what a multimodal prompt eval can afford — with images in history
	// long vision runs compacting BEFORE prefill turns into a multi-minute
	// stall. Tool-output budgets shrink in lockstep (same clamp), so the model
	// never goes blind on tool output while compaction is still pending.
	// Default 0 = disabled: pure window-based behavior, same as upstream — opt
	// in explicitly via ~/.ollama/env for image-heavy runs.
	CompactAtTokens = Uint("OLLAMA_AGENT_COMPACT_AT_TOKENS", 0)
	// StallTimeoutSec bounds how long a single streaming /api/chat request may
	// stay silent before the client cancels it and retries (incident
	// 2026-12-10: a 9-minute server-side prompt eval ended in HTTP 500 and
	// killed an unattended agent run). 0 disables the watchdog.
	StallTimeoutSec = Uint("OLLAMA_AGENT_STALL_TIMEOUT_SEC", 600)
	// StallRetries is how many times Client.Chat re-sends a request that was
	// canceled by the stall watchdog or died with a transport/server error.
	StallRetries = Uint("OLLAMA_AGENT_STALL_RETRIES", 2)
	// ViewImageMaxDim downscales images loaded via view_image so their longest
	// side is at most this many pixels before attaching (default 1568, the
	// usual vision-model sweet spot; 0 keeps the original resolution). Large
	// screenshots cost one vision token per ~28x28 patch, so capping the size
	// bounds both upload volume and server-side encode time.
	ViewImageMaxDim = Uint("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", 1568)
	// VideoFPS is the recording fps for view_video screen clips; llama.cpp
	// mtmd resamples server-side to --video-fps (default 5).
	VideoFPS = Uint("OLLAMA_AGENT_VIDEO_FPS", 5)
	// VideoDurationSec is the default recording length (seconds) for
	// view_video screen clips (default 2).
	VideoDurationSec = Uint("OLLAMA_AGENT_VIDEO_DURATION_SEC", 2)
	// ScreenshotMaxDim caps the longest side of a `screenshot` attachment
	// (default 1920, the native screen resolution). 0 = native, never downscale.
	// Clicks use normalized coordinates, so downscaling the *view* never breaks
	// the click; the cap only bounds vision tokens. Set 0 for full native.
	ScreenshotMaxDim = Uint("OLLAMA_AGENT_SCREENSHOT_MAX_DIM", 1920)
	// ZoomMaxDim caps the longest side of a `zoom` crop (default 1920).
	// 0 = no cap (native crop, upscaled if requested).
	ZoomMaxDim = Uint("OLLAMA_AGENT_ZOOM_MAX_DIM", 1920)
	// ClickVerify (default 1) attaches a fresh screenshot after a `click` so
	// the model can confirm the UI changed instead of trusting the click blindly.
	ClickVerify = Uint("OLLAMA_AGENT_CLICK_VERIFY", 1)
	// ClickSettleMs is how long `click` waits after the xdotool click before
	// capturing the verification screenshot (default 400ms).
	ClickSettleMs = Uint("OLLAMA_AGENT_CLICK_SETTLE_MS", 400)
	// ClickFocusFirst (default 1) focuses the window under the click point
	// before clicking, so a click on a background window does not miss.
	ClickFocusFirst = Uint("OLLAMA_AGENT_CLICK_FOCUS_FIRST", 1)
	// HoverSettleMs is how long `hover` waits after mousemove before
	// capturing the preview screenshot (default 400ms).
	HoverSettleMs = Uint("OLLAMA_AGENT_HOVER_SETTLE_MS", 400)
	// SearchFilesDefaultLimit is the default `limit` for search_files when the
	// model does not pass one (default 25, preserving prior behaviour). 0
	// falls back to 25 in the tool — a 0 limit would return nothing.
	SearchFilesDefaultLimit = Uint("OLLAMA_AGENT_SEARCH_FILES_DEFAULT_LIMIT", 25)
)

func Uint64(key string, defaultValue uint64) func() uint64 {
	return func() uint64 {
		if s := Var(key); s != "" {
			if n, err := strconv.ParseUint(s, 10, 64); err != nil {
				slog.Warn("invalid environment variable, using default", "key", key, "value", s, "default", defaultValue)
			} else {
				return n
			}
		}

		return defaultValue
	}
}

// Set aside VRAM per GPU
var GpuOverhead = Uint64("OLLAMA_GPU_OVERHEAD", 0)

// DefaultLlamaCPPPath is the built-in directory of the default llama.cpp build.
const DefaultLlamaCPPPath = "/usr/local/lib/ollama"

// LlamaCPPPath returns the effective llama.cpp build directory (llama-server
// + ggml backends) for display/config: OLLAMA_WHERE_IS_MY_LLAMA_CPP if set,
// otherwise DefaultLlamaCPPPath. It is used by AsMap() to report the resolved
// path. Note ml/path.go reads the raw env var itself and only honours an
// explicit override (when unset, normal auto-detection applies).
func LlamaCPPPath() string {
	if s := String("OLLAMA_WHERE_IS_MY_LLAMA_CPP")(); s != "" {
		return s
	}
	return DefaultLlamaCPPPath
}

type EnvVar struct {
	Name        string
	Value       any
	Description string
}

// AsMap returns every global variable known to this binary, keyed by name.
// It is derived from the single registry in registry.go — add new variables
// there, never here.
func AsMap() map[string]EnvVar {
	specs := Specs()
	ret := make(map[string]EnvVar, len(specs))
	for _, s := range specs {
		var val any
		if s.Value != nil {
			val = s.Value()
		}
		ret[s.Name] = EnvVar{Name: s.Name, Value: val, Description: s.Description}
	}
	return ret
}

// Values returns the settings for logging, without proxy credentials.
func Values() map[string]string {
	vals := make(map[string]string)
	for k, v := range AsMap() {
		vals[k] = fmt.Sprintf("%v", v.Value)
	}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		if s, ok := vals[k]; ok {
			vals[k] = s[strings.LastIndex(s, "@")+1:]
		}
	}
	return vals
}

// envFilesOnce caches the parsed env files for the process lifetime.
// The user file (~/.ollama/env) is kept in a separate map because it has
// HIGHER priority than the process environment (canonical order:
// ~/.ollama/env > process env > /etc/ollama/env).
var (
	envFilesOnce   sync.Once
	sysEnvFilesMap map[string]string // system files: /etc/ollama/env
	userEnvFileMap map[string]string // user file:  ~/.ollama/env
)

// envFileDirs is the list of directories scanned for an `env` file (system-wide).
// Overridable in tests via setEnvFileDirsForTest.
var envFileDirs = []string{filepath.Join("/etc", "ollama")}

func setEnvFileDirsForTest(dirs ...string) {
	envFileDirs = dirs
	resetCacheForTest()
}

// SetEnvFileDirsForTest overrides the system env-file directories (tests in
// OTHER packages: agent, cmd, …). The real /etc/ollama/env must never leak into
// tests — a machine-level value like OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM would
// silently override t.Setenv and break downscale/threshold assertions.
func SetEnvFileDirsForTest(dirs ...string) {
	setEnvFileDirsForTest(dirs...)
}

// parseEnvFile parses a single KEY=VALUE config file. Lines: blank and
// '#'-prefixed are ignored, no inline comments. Values keep their quotes
// stripped like process env vars.
func parseEnvFile(path string) map[string]string {
	m := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		m[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), "\"'")
	}
	return m
}

func loadAllEnvFiles() {
	sys := make(map[string]string)
	for _, d := range envFileDirs {
		for k, v := range parseEnvFile(filepath.Join(d, "env")) {
			sys[k] = v
		}
	}
	user := map[string]string{}
	if home, err := os.UserHomeDir(); err == nil {
		user = parseEnvFile(filepath.Join(home, ".ollama", "env"))
	}
	sysEnvFilesMap = sys
	userEnvFileMap = user
}

// resetCacheForTest clears the cached env files (tests only).
func resetCacheForTest() {
	envFilesOnce = sync.Once{}
	sysEnvFilesMap = nil
	userEnvFileMap = nil
}

// ResetCacheForTest is the exported variant for tests in OTHER packages
// (agent, cmd, …) that isolate HOME via t.Setenv/os.Setenv: envconfig caches
// env files with sync.Once, so without a reset the real ~/.ollama/env of the
// machine running the tests leaks into the assertions.
func ResetCacheForTest() {
	resetCacheForTest()
}

// Reload re-parses all env layers (~/.ollama/env > process env > /etc/ollama/env)
// so Var/ToolEnabled see edits made to the files since startup. Without this a
// running TUI keeps stale toggle values (e.g. OLLAMA_AGENT_TOOL_HIBERNATE) until
// restart — a tool registry rebuild still reads the cached maps, not the file.
func Reload() {
	resetCacheForTest()
}

// Var returns an environment variable stripped of leading and trailing quotes or spaces.
// Canonical priority (documented in README / VORON-RUNBOOK):
//
//	~/.ollama/env  >  process env (/etc/ollama/env via systemd)  >  /etc/ollama/env
//
// The user home file represents the most recent explicit choice and therefore
// overrides even values injected into the process environment by systemd.
func Var(key string) string {
	envFilesOnce.Do(loadAllEnvFiles)
	if v := strings.Trim(strings.TrimSpace(userEnvFileMap[key]), "\"'"); v != "" {
		return v
	}
	if v := strings.Trim(strings.TrimSpace(os.Getenv(key)), "\"'"); v != "" {
		return v
	}
	return sysEnvFilesMap[key]
}

// ToolEnabled reports whether an opt-in agent tool toggle is ENABLED.
// Used for variables named OLLAMA_AGENT_TOOL_* whose value 1 means "ON":
//
//	"1","true","on","yes"   => enabled
//	unset ("")             => enabled (feature default-on)
//	"0","false","no","off" => disabled
//
// Any other/unknown value is treated as enabled, so a stray non-zero string
// never accidentally disables a tool.
func ToolEnabled(key string) bool {
	switch strings.ToLower(strings.TrimSpace(Var(key))) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// SourceOf reports which layer supplies the effective value for key under the
// canonical priority ~/.ollama/env > process env > /etc/ollama/env.
// It returns "~/.ollama/env", "process env" or "/etc/ollama/env", or ""
// when no layer sets a non-empty value (the built-in default applies).
func SourceOf(key string) string {
	envFilesOnce.Do(loadAllEnvFiles)
	if v := strings.Trim(strings.TrimSpace(userEnvFileMap[key]), "\"'"); v != "" {
		return "~/.ollama/env"
	}
	if v := strings.Trim(strings.TrimSpace(os.Getenv(key)), "\"'"); v != "" {
		return "process env"
	}
	if sysEnvFilesMap[key] != "" {
		return "/etc/ollama/env"
	}
	return ""
}

// serverConfigData holds the parsed fields from ~/.ollama/server.json.
type serverConfigData struct {
	DisableOllamaCloud bool `json:"disable_ollama_cloud,omitempty"`
}

var (
	serverCfgMu     sync.RWMutex
	serverCfgLoaded bool
	serverCfg       serverConfigData
)

func loadServerConfig() {
	serverCfgMu.RLock()
	if serverCfgLoaded {
		serverCfgMu.RUnlock()
		return
	}
	serverCfgMu.RUnlock()

	cfg := serverConfigData{}
	home, err := os.UserHomeDir()
	if err == nil {
		path := filepath.Join(home, ".ollama", "server.json")
		data, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				slog.Debug("envconfig: could not read server config", "error", err)
			}
		} else if err := json.Unmarshal(data, &cfg); err != nil {
			slog.Debug("envconfig: could not parse server config", "error", err)
		}
	}

	serverCfgMu.Lock()
	defer serverCfgMu.Unlock()
	if serverCfgLoaded {
		return
	}
	serverCfg = cfg
	serverCfgLoaded = true
}

func cachedServerConfig() serverConfigData {
	serverCfgMu.RLock()
	defer serverCfgMu.RUnlock()
	return serverCfg
}

// ReloadServerConfig refreshes the cached ~/.ollama/server.json settings.
func ReloadServerConfig() {
	serverCfgMu.Lock()
	serverCfgLoaded = false
	serverCfg = serverConfigData{}
	serverCfgMu.Unlock()

	loadServerConfig()
}

// NoCloud returns true if Ollama cloud features are disabled,
// checking both the OLLAMA_NO_CLOUD environment variable and
// the disable_ollama_cloud field in ~/.ollama/server.json.
func NoCloud() bool {
	if NoCloudEnv() {
		return true
	}
	loadServerConfig()
	return cachedServerConfig().DisableOllamaCloud
}

// NoCloudSource returns the source of the cloud-disabled decision.
// Returns "none", "env", "config", or "both".
func NoCloudSource() string {
	envDisabled := NoCloudEnv()
	loadServerConfig()
	configDisabled := cachedServerConfig().DisableOllamaCloud

	switch {
	case envDisabled && configDisabled:
		return "both"
	case envDisabled:
		return "env"
	case configDisabled:
		return "config"
	default:
		return "none"
	}
}
