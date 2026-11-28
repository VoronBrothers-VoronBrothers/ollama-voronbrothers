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
	"runtime"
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

func BoolWithDefault(k string) func(defaultValue bool) bool {
	return func(defaultValue bool) bool {
		if s := Var(k); s != "" {
			b, err := strconv.ParseBool(s)
			if err != nil {
				return true
			}

			return b
		}

		return defaultValue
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
	// NoHistory disables readline history.
	NoHistory = Bool("OLLAMA_NOHISTORY")
	// NoPrune disables pruning of model blobs on startup.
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

func AsMap() map[string]EnvVar {
	ret := map[string]EnvVar{
		"OLLAMA_DEBUG":                 {"OLLAMA_DEBUG", LogLevel(), "Show additional debug information (e.g. OLLAMA_DEBUG=1)"},
		"OLLAMA_DEBUG_LOG_REQUESTS":    {"OLLAMA_DEBUG_LOG_REQUESTS", DebugLogRequests(), "Log inference request bodies and replay curl commands to a temp directory"},
		"OLLAMA_GO_TEMPLATE":           {"OLLAMA_GO_TEMPLATE", GoTemplate(true), "Enable Modelfile TEMPLATE based rendering when available"},
		"OLLAMA_FLASH_ATTENTION":       {"OLLAMA_FLASH_ATTENTION", FlashAttention(false), "Enabled flash attention"},
		"OLLAMA_KV_CACHE_TYPE":         {"OLLAMA_KV_CACHE_TYPE", KvCacheType(), "Quantization type for the K/V cache (default: f16)"},
		"OLLAMA_GPU_OVERHEAD":          {"OLLAMA_GPU_OVERHEAD", GpuOverhead(), "Reserve a portion of VRAM per GPU (bytes)"},
		"OLLAMA_IGPU_ENABLE":           {"OLLAMA_IGPU_ENABLE", String("OLLAMA_IGPU_ENABLE")(), "Enable integrated GPUs"},
		"LLAMA_ARG_FIT":                {"LLAMA_ARG_FIT", String("LLAMA_ARG_FIT")(), "Enable llama.cpp automatic fit of unset memory options (default \"on\")"},
		"LLAMA_ARG_FIT_TARGET":         {"LLAMA_ARG_FIT_TARGET", String("LLAMA_ARG_FIT_TARGET")(), "Target free VRAM margin per device for llama.cpp fit (MiB)"},
		"LLAMA_ARG_BATCH":              {"LLAMA_ARG_BATCH", String("LLAMA_ARG_BATCH")(), "llama-server prompt batch cap: max logical tokens per iteration (default 2048)"},
		"LLAMA_ARG_UBATCH":             {"LLAMA_ARG_UBATCH", String("LLAMA_ARG_UBATCH")(), "llama-server physical chunk size fed to each GPU kernel (ubatch, default 512); lowers kernel time vs watchdog timeouts"},
		"OLLAMA_HOST":                  {"OLLAMA_HOST", Host(), "IP Address for the ollama server (default 127.0.0.1:11434)"},
		"OLLAMA_BIND":                  {"OLLAMA_BIND", BindAddress(), "Server listen address (default: same as OLLAMA_HOST or 127.0.0.1:11434)"},
		"OLLAMA_URL":                   {"OLLAMA_URL", ClientURL(), "Client connection target for TUI/CLI (default: same as OLLAMA_HOST)"},
		"OLLAMA_KEEP_ALIVE":            {"OLLAMA_KEEP_ALIVE", KeepAlive(), "The duration that models stay loaded in memory (default \"5m\")"},
		"OLLAMA_LLM_LIBRARY":           {"OLLAMA_LLM_LIBRARY", LLMLibrary(), "Set LLM library to bypass autodetection"},
		"OLLAMA_WHERE_IS_MY_LLAMA_CPP": {"OLLAMA_WHERE_IS_MY_LLAMA_CPP", LlamaCPPPath(), "Active llama.cpp build directory (default /usr/local/lib/ollama)"},
		"OLLAMA_LOAD_TIMEOUT":          {"OLLAMA_LOAD_TIMEOUT", LoadTimeout(), "How long to allow model loads to stall before giving up (default \"5m\")"},
		"OLLAMA_MAX_LOADED_MODELS":     {"OLLAMA_MAX_LOADED_MODELS", MaxRunners(), "Maximum number of loaded models per GPU"},
		"OLLAMA_MAX_TRANSFER_STREAMS":  {"OLLAMA_MAX_TRANSFER_STREAMS", MaxTransferStreams(), "Maximum parallel transfer streams for safetensors model pulls/pushes (default 4)"},
		"OLLAMA_MAX_QUEUE":             {"OLLAMA_MAX_QUEUE", MaxQueue(), "Maximum number of queued requests"},
		"OLLAMA_MODELS":                {"OLLAMA_MODELS", Models(), "The path to the models directory"},
		"OLLAMA_NO_CLOUD":              {"OLLAMA_NO_CLOUD", NoCloud(), "Disable Ollama cloud features (remote inference and web search)"},
		"OLLAMA_NOHISTORY":             {"OLLAMA_NOHISTORY", NoHistory(), "Do not preserve readline history"},
		"OLLAMA_NOPRUNE":               {"OLLAMA_NOPRUNE", NoPrune(), "Do not prune model blobs on startup"},
		"OLLAMA_NUM_PARALLEL":          {"OLLAMA_NUM_PARALLEL", NumParallel(), "Maximum number of parallel requests (0 selects the backend default)"},
		"OLLAMA_ORIGINS":               {"OLLAMA_ORIGINS", AllowedOrigins(), "A comma separated list of allowed origins"},
		"OLLAMA_SCHED_SPREAD":          {"OLLAMA_SCHED_SPREAD", SchedSpread(), "Always schedule model across all GPUs"},
		"OLLAMA_CONTEXT_LENGTH":        {"OLLAMA_CONTEXT_LENGTH", ContextLength(), "Context length to use unless otherwise specified (default: 4k/32k/256k based on VRAM)"},
		"OLLAMA_CREATE_REMOTE":         {"OLLAMA_CREATE_REMOTE", CreateRemote(), "Force model creation through the server API even when the server is local"},
		"OLLAMA_EDITOR":                {"OLLAMA_EDITOR", Editor(), "Path to editor for interactive prompt editing (Ctrl+G)"},
		"OLLAMA_REMOTES":               {"OLLAMA_REMOTES", Remotes(), "Allowed hosts for remote models (default \"ollama.com\")"},

		// TUI / agent (lama launcher + bee sub-agents)
		"LAMA_MODEL":                     {"LAMA_MODEL", LAMADefaultModel(), "Default model of the `lama` TUI launcher binary (required, no built-in default)"},
		"BEE_AGENT_MODEL":                {"BEE_AGENT_MODEL", BeeBrain(), "Default brain model for bee sub-agents spawned by delegate (required, independent of LAMA_MODEL)"},
		"OLLAMA_AGENT_DISABLE_WEBSEARCH": {"OLLAMA_AGENT_DISABLE_WEBSEARCH", String("OLLAMA_AGENT_DISABLE_WEBSEARCH")(), "Disable the agent's web_search / web_fetch tools"},
		"OLLAMA_AGENT_DISABLE_SHELL":     {"OLLAMA_AGENT_DISABLE_SHELL", String("OLLAMA_AGENT_DISABLE_SHELL")(), "Disable the agent's shell tools (bash / powershell)"},
		"OLLAMA_AGENT_DISABLE_DELEGATE":  {"OLLAMA_AGENT_DISABLE_DELEGATE", String("OLLAMA_AGENT_DISABLE_DELEGATE")(), "Disable the delegate tool (sub-agent spawn/pause/feed/stop)"},
		"OLLAMA_BASH_PERSONAL":           {"OLLAMA_BASH_PERSONAL", String("OLLAMA_BASH_PERSONAL")(), "Personal bash profile (rc.sh sourcing + aliases); set off|no|0|false for plain bash"},
		"OLLAMA_SKILLS":                  {"OLLAMA_SKILLS", String("OLLAMA_SKILLS")(), "Extra skills directory for the agent (default ~/.ollama/skills)"},

		// External providers / prompts
		"OLLAMA_HOME":                   {"OLLAMA_HOME", String("OLLAMA_HOME")(), "Base dir for ollama-owned config: providers.json, system prompt (default ~/.ollama)"},
		"OLLAMA_PROVIDERS_CONFIG":       {"OLLAMA_PROVIDERS_CONFIG", String("OLLAMA_PROVIDERS_CONFIG")(), "Explicit path to providers.json (default $OLLAMA_HOME/providers.json)"},
		"OLLAMA_EXTERNAL_SYSTEM_PROMPT": {"OLLAMA_EXTERNAL_SYSTEM_PROMPT", String("OLLAMA_EXTERNAL_SYSTEM_PROMPT")(), "File whose contents replace the built-in system prompt"},

		// Cloud / desktop app
		"OLLAMA_CLOUD_BASE_URL": {"OLLAMA_CLOUD_BASE_URL", String("OLLAMA_CLOUD_BASE_URL")(), "Cloud proxy base URL (default https://ollama.com:443)"},
		"OLLAMA_CORS":           {"OLLAMA_CORS", Bool("OLLAMA_CORS")(), "Allow cross-origin requests from the desktop app UI"},
		"OLLAMA_DOT_COM_URL":    {"OLLAMA_DOT_COM_URL", String("OLLAMA_DOT_COM_URL")(), "Override the ollama.com URL used by the desktop UI (default https://ollama.com)"},
		"OLLAMA_APP_DB_PATH":    {"OLLAMA_APP_DB_PATH", String("OLLAMA_APP_DB_PATH")(), "Desktop app: path to its local SQLite database (~/.ollama/app.db)"},

		// Misc server switches
		"OLLAMA_AUTH":       {"OLLAMA_AUTH", UseAuth(), "Enable client-server authentication"},
		"OLLAMA_EXPERIMENT": {"OLLAMA_EXPERIMENT", String("OLLAMA_EXPERIMENT")(), "Comma separated experimental feature switches"},

		// Informational
		"HTTP_PROXY":  {"HTTP_PROXY", String("HTTP_PROXY")(), "HTTP proxy"},
		"HTTPS_PROXY": {"HTTPS_PROXY", String("HTTPS_PROXY")(), "HTTPS proxy"},
		"NO_PROXY":    {"NO_PROXY", String("NO_PROXY")(), "No proxy"},
	}

	if runtime.GOOS != "windows" {
		// Windows environment variables are case-insensitive so there's no need to duplicate them
		ret["http_proxy"] = EnvVar{"http_proxy", String("http_proxy")(), "HTTP proxy"}
		ret["https_proxy"] = EnvVar{"https_proxy", String("https_proxy")(), "HTTPS proxy"}
		ret["no_proxy"] = EnvVar{"no_proxy", String("no_proxy")(), "No proxy"}
	}

	if runtime.GOOS != "darwin" {
		ret["CUDA_VISIBLE_DEVICES"] = EnvVar{"CUDA_VISIBLE_DEVICES", CudaVisibleDevices(), "Set which NVIDIA devices are visible"}
		ret["HIP_VISIBLE_DEVICES"] = EnvVar{"HIP_VISIBLE_DEVICES", HipVisibleDevices(), "Set which AMD devices are visible by numeric ID"}
		ret["ROCR_VISIBLE_DEVICES"] = EnvVar{"ROCR_VISIBLE_DEVICES", RocrVisibleDevices(), "Set which AMD devices are visible by UUID or numeric ID"}
		ret["GGML_VK_VISIBLE_DEVICES"] = EnvVar{"GGML_VK_VISIBLE_DEVICES", VkVisibleDevices(), "Set which Vulkan devices are visible by numeric ID"}
		ret["GPU_DEVICE_ORDINAL"] = EnvVar{"GPU_DEVICE_ORDINAL", GpuDeviceOrdinal(), "Set which AMD devices are visible by numeric ID"}
		ret["HSA_OVERRIDE_GFX_VERSION"] = EnvVar{"HSA_OVERRIDE_GFX_VERSION", HsaOverrideGfxVersion(), "Override the gfx used for all detected AMD GPUs"}
		ret["OLLAMA_VULKAN"] = EnvVar{"OLLAMA_VULKAN", EnableVulkan(true), "Enable Vulkan support"}
	}

	return ret
}

func Values() map[string]string {
	vals := make(map[string]string)
	for k, v := range AsMap() {
		vals[k] = fmt.Sprintf("%v", v.Value)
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
