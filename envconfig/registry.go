package envconfig

import (
	"fmt"
	"runtime"
	"strings"
)

// The registry in this file is THE single source of truth for the fork's
// global environment variables. Everything else derives from it:
//
//   - AsMap()          — values + descriptions for TUI "Effective env vars",
//                        CLI help and warnings (map form, for lookups by name);
//   - Specs()          — ordered metadata (sections, samples, comments) that set
//                        the TUI table order and the generated env-file reference;
//   - envFileTemplate — the reference text written to /etc/ollama/env or
//                        ~/.ollama/env (TUI → Service → Recreate env vars).
//
// -----------------------------------------------------------------------------
// HOW TO ADD A NEW GLOBAL VARIABLE (checklist)
// -----------------------------------------------------------------------------
// 1) Declare it HERE: add one spec(...)/VarSpec entry in the right sectionOrder
//    group. This single registration is enough to make the variable appear in:
//      - TUI menu item "Service" → submenu "Effective env vars" (the table is
//        built from Specs(), so a new spec shows up automatically with its
//        effective value + winning source layer),
//      - CLI help / warnings, and
//      - the regenerated ~/.ollama/env reference ("Recreate env vars").
//    No separate lists to maintain: tests in reference_template_test.go fail if
//    the generated template drifts behind AsMap()/Specs().
//
// 2) Persist a documented (commented-out, so it never overrides /etc/ollama/env)
//    line with its semantics into BOTH env files, next to related variables:
//      - ~/.ollama/env   (user override; higher priority than the system file),
//      - /etc/ollama/env (system default; read by systemd via EnvironmentFile).
//    Keep it commented so "Recreate env vars" does not silently change behaviour.
//
// 3) Rebuild both binaries and install them atomically:
//        scripts/voron-build.sh          # see VORON-RUNBOOK.md §3-4
//    Then self-restart the TUI (new konsole window); restart `ollama serve` only
//    if a daemon-read variable changed.
//
// Semantics tip: prefer "empty/unset = default" for on/off switches so an unset
// var keeps built-in behaviour; treat {0,no,off,false} as the explicit OFF set
// (see OLLAMA_BASH_PERSONAL / OLLAMA_KNOWLEDGE_AUTOINDEX). Note some toggles are
// DISABLE_-style and invert this — check the consuming code before documenting.

// section describes one group of variables in the env-file reference.
type section struct {
	title   string
	caption string // optional hint line under the section title
}

// sectionOrder is the display order of sections in the generated env file.
var sectionOrder = []section{
	{"SERVER", "where ollama serve listens"},
	{"CLIENT", "where TUI/CLI connect to"},
	{"MODELS AND STORAGE", ""},
	{"GPU / VRAM", ""},
	{"DEBUG AND DIAGNOSTICS", ""},
	{"CLOUD", ""},
	{"EXTERNAL PROVIDERS (providers.json)", ""},
	{"TUI / AGENT (lama)", ""},
	{"SCHEDULING", ""},
	{"NETWORK / PROXY", ""},
}

// VarSpec is the canonical metadata of one global environment variable.
type VarSpec struct {
	Name        string   // OLLAMA_… variable name
	Section     string   // one of sectionOrder titles
	Description string   // short one-liner for TUI/CLI (English, as elsewhere in the code)
	Sample      string   // sample value in the commented-out env file line
	Comment     []string // documentation lines printed above the sample line
	Value       func() any
	SkipOS      []string // GOOS values where the variable does not apply
}

// spec builds a VarSpec; comment is split on newlines.
func spec(name, section, description, sample, comment string, value func() any, skipOS ...string) VarSpec {
	var lines []string
	for _, l := range strings.Split(comment, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return VarSpec{
		Name:        name,
		Section:     section,
		Description: description,
		Sample:      sample,
		Comment:     lines,
		Value:       value,
		SkipOS:      skipOS,
	}
}

func strVar(name string) func() any { return func() any { return String(name)() } }
func boolVar(name string) func() any {
	return func() any { return Bool(name)() }
}

// specRegistry is the ordered declaration of every global variable.
var specRegistry = []VarSpec{
	// --- SERVER ---------------------------------------------------------
	spec("OLLAMA_BIND", "SERVER",
		"Server listen address (default: same as OLLAMA_HOST or 127.0.0.1:11434)", "0.0.0.0:11434",
		"Listen address. 0.0.0.0 = reachable from the LAN, 127.0.0.1 = local only.",
		func() any { return BindAddress() }),
	spec("OLLAMA_HOST", "SERVER",
		"IP Address for the ollama server (default 127.0.0.1:11434)", "127.0.0.1:11434",
		"Classic upstream variable (still honoured when OLLAMA_BIND is unset).",
		func() any { return Host() }),

	// --- CLIENT ---------------------------------------------------------
	spec("OLLAMA_URL", "CLIENT",
		"Client connection target for TUI/CLI (default: same as OLLAMA_HOST)", "127.0.0.1:11434",
		"Client target. Default: same as OLLAMA_BIND/OLLAMA_HOST.",
		func() any { return ClientURL() }),
	spec("OLLAMA_ORIGINS", "CLIENT",
		"A comma separated list of allowed origins", "http://localhost:3000",
		"Allowed CORS origins for the web UI (comma separated).",
		func() any { return AllowedOrigins() }),
	spec("OLLAMA_CORS", "CLIENT",
		"Allow cross-origin requests from the desktop app UI", "1",
		"Desktop app: allow cross-origin requests from the bundled UI.",
		boolVar("OLLAMA_CORS")),
	spec("OLLAMA_DOT_COM_URL", "CLIENT",
		"Override the ollama.com URL used by the desktop UI (default https://ollama.com)", "https://ollama.com",
		"Desktop app: override the ollama.com URL used by the UI.",
		strVar("OLLAMA_DOT_COM_URL")),
	spec("OLLAMA_APP_DB_PATH", "CLIENT",
		"Desktop app: path to its local SQLite database (~/.ollama/app.db)", "/home/user/.ollama/app.db",
		"Desktop app: path to its local SQLite database.",
		strVar("OLLAMA_APP_DB_PATH")),

	// --- MODELS AND STORAGE ---------------------------------------------
	spec("OLLAMA_MODELS", "MODELS AND STORAGE",
		"The path to the models directory", "/usr/share/ollama/.ollama/models",
		"Models directory. Default: ~/.ollama/models",
		func() any { return Models() }),
	spec("OLLAMA_KEEP_ALIVE", "MODELS AND STORAGE",
		"The duration that models stay loaded in memory (default \"5m\")", "20m",
		"How long a model stays in VRAM after the last request. Default: 5m",
		func() any { return KeepAlive() }),
	spec("OLLAMA_MAX_LOADED_MODELS", "MODELS AND STORAGE",
		"Maximum number of loaded models per GPU", "2",
		"How many models may stay loaded at once. 0 = auto.",
		func() any { return MaxRunners() }),
	spec("OLLAMA_NUM_PARALLEL", "MODELS AND STORAGE",
		"Maximum number of parallel requests (0 selects the backend default)", "1",
		"Parallel requests per loaded model. Default: 1",
		func() any { return NumParallel() }),
	spec("OLLAMA_MAX_QUEUE", "MODELS AND STORAGE",
		"Maximum number of queued requests", "512",
		"Maximum queued requests. Default: 512",
		func() any { return MaxQueue() }),
	spec("OLLAMA_CONTEXT_LENGTH", "MODELS AND STORAGE",
		"Context length to use unless otherwise specified (default: 4k/32k/256k based on VRAM)", "32768",
		"Default context length when the model does not define one.\n0 = pick 4k / 32k / 256k based on free VRAM.",
		func() any { return ContextLength() }),
	spec("OLLAMA_LOAD_TIMEOUT", "MODELS AND STORAGE",
		"How long to allow model loads to stall before giving up (default \"5m\")", "5m",
		"How long a model load may stall before giving up. Default: 5m",
		func() any { return LoadTimeout() }),
	spec("OLLAMA_NOPRUNE", "MODELS AND STORAGE",
		"Do not prune model blobs on startup", "1",
		"Do not delete old blobs on startup.",
		func() any { return NoPrune() }),
	spec("OLLAMA_MAX_TRANSFER_STREAMS", "MODELS AND STORAGE",
		"Maximum parallel transfer streams for safetensors model pulls/pushes (default 4)", "4",
		"Parallel streams for safetensors pull/push. Default: 4",
		func() any { return MaxTransferStreams() }),
	spec("OLLAMA_REMOTES", "MODELS AND STORAGE",
		"Allowed hosts for remote models (default \"ollama.com\")", "ollama.com,huggingface.co",
		"Allowed hosts for remote model pulls. Default: ollama.com",
		func() any { return Remotes() }),

	// --- GPU / VRAM ------------------------------------------------------
	spec("OLLAMA_FLASH_ATTENTION", "GPU / VRAM",
		"Enabled flash attention", "1",
		"Flash Attention: faster, uses more VRAM. On by default on supported GPUs.",
		func() any { return FlashAttention(false) }),
	spec("OLLAMA_KV_CACHE_TYPE", "GPU / VRAM",
		"Fallback quantization type for the K/V cache (default: f16)", "q4_1",
		"K/V cache quantization fallback for models WITHOUT a per-model kv_cache_type*\nparameter: f16 (full), q8_0, q4_0, q4_1, iq4_nl, q5_0/q5_1. Per-model override:\nPARAMETER kv_cache_type_k / kv_cache_type_v in the Modelfile.",
		func() any { return KvCacheType() }),
	spec("OLLAMA_KV_CACHE_DIR", "GPU / VRAM",
		"MLX conversation cache directory (default: OS user cache directory)", "",
		"Directory for MLX persistent conversation caches.\n(Upstream #19745; applies to the MLX backend.)",
		func() any { return KvCacheDir() }),
	spec("OLLAMA_KV_CACHE_SIZE", "GPU / VRAM",
		"MLX conversation disk-cache capacity in bytes (default: automatic; 0 disables)", "",
		"Overrides the automatic disk capacity for MLX conversation caches,\nin bytes. Zero disables caching.",
		func() any { return KvCacheSize() }),
	spec("OLLAMA_KV_CACHE_POLICY", "GPU / VRAM",
		"MLX idle cache retention: balanced (default), lean or warm", "",
		"Retention policy for inactive MLX conversation caches:\nbalanced, lean or warm.",
		func() any { return KvCachePolicy() }),
	spec("OLLAMA_ENGRAM_EMBED_LAZY_MODE_ENABLED", "GPU / VRAM",
		"Read engram/PLE tensors (per-layer token embeddings) on demand from disk instead of RAM/VRAM", "1",
		"Engram/PLE lazy loading: when on, llama-server starts with --lazy-mode on,\nso the big n-gram embedding table stays on the model file (SSD) and its rows\nare read on demand. Saves VRAM/RAM on models with engram tables (Qwen4,\nDeepSeek V4-like). No -ot override is added on purpose: a user tensor override\nmakes llama.cpp --fit abort and OOM (ggml-org/llama.cpp#27872). Off by default.",
		func() any { return EngramEmbedLazyMode() }),
	spec("OLLAMA_SWA_FULL", "GPU / VRAM",
		"Keep the full-size sliding-window-attention cache for vision models (default: off)", "1",
		"Pass --swa-full to llama-server for VISION/multimodal models only. Workaround for\nggml-org/llama.cpp#21831: with SWA/recurrent models, reusing a KV cache after abrupt\nhistory changes can silently re-process and stall the server (low prompt-cache\nsimilarity). Keeping the full window keeps long vision runs stable at the cost of\nextra RAM; text-only models never attach images and keep the small cache. Off by default.",
		func() any { return SwaFull() }),
	spec("OLLAMA_GPU_OVERHEAD", "GPU / VRAM",
		"Reserve a portion of VRAM per GPU (bytes)", "0",
		"Reserve VRAM per GPU, in bytes.",
		func() any { return GpuOverhead() }),
	spec("OLLAMA_IGPU_ENABLE", "GPU / VRAM",
		"Enable integrated GPUs", "0",
		"Allow integrated GPUs to be used.",
		strVar("OLLAMA_IGPU_ENABLE")),
	spec("OLLAMA_VULKAN", "GPU / VRAM",
		"Enable Vulkan support", "1",
		"Enable the Vulkan backend.",
		func() any { return EnableVulkan(true) }, "darwin"),
	spec("OLLAMA_LLM_LIBRARY", "GPU / VRAM",
		"Set LLM library to bypass autodetection", "",
		"Force a specific llama.cpp build instead of autodetection.",
		func() any { return LLMLibrary() }),
	spec("OLLAMA_WHERE_IS_MY_LLAMA_CPP", "GPU / VRAM",
		"Active llama.cpp build directory (default /usr/local/lib/ollama)", "/usr/local/lib/ollama",
		"Active llama.cpp build directory (llama-server + ggml backends). Point this at\na new build to switch engines quickly without rebuilding ollama.\nDefault: /usr/local/lib/ollama",
		func() any { return LlamaCPPPath() }),
	spec("CUDA_VISIBLE_DEVICES", "GPU / VRAM",
		"Set which NVIDIA devices are visible", "0",
		"Restrict visible GPUs (CUDA / ROCm / Vulkan / AMD ordinal).",
		func() any { return CudaVisibleDevices() }, "darwin"),
	spec("HIP_VISIBLE_DEVICES", "GPU / VRAM",
		"Set which AMD devices are visible by numeric ID", "0", "",
		func() any { return HipVisibleDevices() }, "darwin"),
	spec("ROCR_VISIBLE_DEVICES", "GPU / VRAM",
		"Set which AMD devices are visible by UUID or numeric ID", "0", "",
		func() any { return RocrVisibleDevices() }, "darwin"),
	spec("GGML_VK_VISIBLE_DEVICES", "GPU / VRAM",
		"Set which Vulkan devices are visible by numeric ID", "0", "",
		func() any { return VkVisibleDevices() }, "darwin"),
	spec("GPU_DEVICE_ORDINAL", "GPU / VRAM",
		"Set which AMD devices are visible by numeric ID", "0", "",
		func() any { return GpuDeviceOrdinal() }, "darwin"),
	spec("HSA_OVERRIDE_GFX_VERSION", "GPU / VRAM",
		"Override the gfx used for all detected AMD GPUs", "10.3.0",
		"Pretend an unsupported AMD GPU is a known one (e.g. gfx1030).",
		func() any { return HsaOverrideGfxVersion() }, "darwin"),
	spec("LLAMA_ARG_FIT", "GPU / VRAM",
		"Enable llama.cpp automatic fit of unset memory options (default \"on\")", "on",
		"llama.cpp automatic memory fit (default \"on\") and its VRAM margin in MiB.",
		strVar("LLAMA_ARG_FIT")),
	spec("LLAMA_ARG_FIT_TARGET", "GPU / VRAM",
		"Target free VRAM margin per device for llama.cpp fit (MiB)", "1024", "",
		strVar("LLAMA_ARG_FIT_TARGET")),
	spec("LLAMA_ARG_BATCH", "GPU / VRAM",
		"llama-server prompt batch cap: max logical tokens per iteration (default 2048)", "1024",
		"Prompt processing batch caps for llama-server: logical max tokens per\niteration (default 2048) and physical chunk size fed to each GPU kernel\n(ubatch, default 512). Lowering ubatch shortens kernels, which guards\nagainst the driver watchdog killing long prompts.\nNOTE: crashes during generation are NOT fixed by this — see GGML_CUDA_DISABLE_GRAPHS.",
		strVar("LLAMA_ARG_BATCH")),
	spec("LLAMA_ARG_UBATCH", "GPU / VRAM",
		"llama-server physical chunk size fed to each GPU kernel (ubatch, default 512); lowers kernel time vs watchdog timeouts", "256", "",
		strVar("LLAMA_ARG_UBATCH")),
	spec("GGML_CUDA_DISABLE_GRAPHS", "GPU / VRAM",
		"Disable llama.cpp CUDA graphs (1 = off). Workaround for the sm_120 GPU-channel hang: RC watchdog + Xid 8 -> 'CUDA error: the launch timed out and was terminated'", "1",
		"Disable CUDA graphs in llama.cpp (1 = off).\nBlackwell sm_120 (RTX 50xx): graph replay may wedge the GPU channel, the\ndriver RC watchdog fires after 7 s -> kernel \"Xid 8\" -> llama-server aborts\nwith \"CUDA error: the launch timed out and was terminated\".\nCost: ~10-15% generation speed. Remove/false if a fixed llama.cpp build is used.\nNOTE: this line lives ACTIVE in /etc/ollama/env; in ~/.ollama/env it is kept\ncommented out so that \"Recreate env vars\" does not change behaviour.",
		strVar("GGML_CUDA_DISABLE_GRAPHS")),

	// --- DEBUG AND DIAGNOSTICS -------------------------------------------
	spec("OLLAMA_DEBUG", "DEBUG AND DIAGNOSTICS",
		"Show additional debug information (e.g. OLLAMA_DEBUG=1)", "1",
		"Log level: 0/false = info (default), 1/true = debug, 2 = trace.",
		func() any { return LogLevel() }),
	spec("OLLAMA_DEBUG_LOG_REQUESTS", "DEBUG AND DIAGNOSTICS",
		"Log inference request bodies and replay curl commands to a temp directory", "1",
		"Dump inference request bodies and replayable curl commands to a temp dir.",
		func() any { return DebugLogRequests() }),
	spec("OLLAMA_GO_TEMPLATE", "DEBUG AND DIAGNOSTICS",
		"Enable Modelfile TEMPLATE based rendering when available", "1",
		"Render Modelfile TEMPLATE (Go templates) when the model has one.",
		func() any { return GoTemplate(true) }),
	spec("OLLAMA_AUTH", "DEBUG AND DIAGNOSTICS",
		"Enable client-server authentication", "1",
		"Server-side authentication between client and server.",
		func() any { return UseAuth() }),
	spec("OLLAMA_EXPERIMENT", "DEBUG AND DIAGNOSTICS",
		"Comma separated experimental feature switches", "",
		"Comma separated experimental feature switches.",
		strVar("OLLAMA_EXPERIMENT")),

	// --- CLOUD -----------------------------------------------------------
	spec("OLLAMA_NO_CLOUD", "CLOUD",
		"Disable Ollama cloud features (remote inference and web search)", "1",
		"Disable cloud features (remote inference, web search).",
		func() any { return NoCloud() }),
	spec("OLLAMA_CLOUD_BASE_URL", "CLOUD",
		"Cloud proxy base URL (default https://ollama.com:443)", "",
		"Override the cloud proxy base URL (testing / self-hosted proxy).",
		strVar("OLLAMA_CLOUD_BASE_URL")),

	// --- EXTERNAL PROVIDERS ----------------------------------------------
	spec("OLLAMA_PROVIDERS_CONFIG", "EXTERNAL PROVIDERS (providers.json)",
		"Explicit path to providers.json (default $OLLAMA_HOME/providers.json)", "/home/user/.ollama/providers.json",
		"Explicit path to providers.json. Default: $OLLAMA_HOME/providers.json\nor ~/.ollama/providers.json",
		strVar("OLLAMA_PROVIDERS_CONFIG")),
	spec("OLLAMA_HOME", "EXTERNAL PROVIDERS (providers.json)",
		"Base dir for ollama-owned config: providers.json, system prompt (default ~/.ollama)", "/home/user/.ollama",
		"Base directory for ollama-owned config (providers.json, prompt file).",
		strVar("OLLAMA_HOME")),
	spec("OLLAMA_EXTERNAL_SYSTEM_PROMPT", "EXTERNAL PROVIDERS (providers.json)",
		"File whose contents replace the built-in system prompt", "/home/user/.ollama/system-prompt.md",
		"Replace the built-in system prompt with the one from this file.",
		strVar("OLLAMA_EXTERNAL_SYSTEM_PROMPT")),
	spec("OLLAMA_CREATE_REMOTE", "EXTERNAL PROVIDERS (providers.json)",
		"Force model creation through the server API even when the server is local", "1",
		"Force model creation through the server API even when the server is local.",
		func() any { return CreateRemote() }),

	// --- TUI / AGENT ------------------------------------------------------
	spec("LAMA_MODEL", "TUI / AGENT (lama)",
		"Default model of the `lama` TUI launcher binary (required, no built-in default)", "lama",
		"TUI launcher's model (REQUIRED, no built-in default).",
		func() any { return LAMADefaultModel() }),
	spec("BEE_AGENT_MODEL", "TUI / AGENT (lama)",
		"Default brain model for bee sub-agents spawned by delegate (required, independent of LAMA_MODEL)", "your/provider/model",
		"Sub-agent (bee) brain model (REQUIRED, no built-in default).\nSeparate variable from LAMA_MODEL — bee and lama are independent.",
		func() any { return BeeBrain() }),
	spec("OLLAMA_AGENT_DISABLE_WEBSEARCH", "TUI / AGENT (lama)",
		"Disable the agent's web_search / web_fetch tools", "1",
		"Disable the agent's web_search / web_fetch tools.",
		strVar("OLLAMA_AGENT_DISABLE_WEBSEARCH")),
	spec("OLLAMA_AGENT_DISABLE_SHELL", "TUI / AGENT (lama)",
		"Disable the agent's shell tools (bash / powershell)", "1",
		"Disable the agent's shell tools (bash / powershell).",
		strVar("OLLAMA_AGENT_DISABLE_SHELL")),
	spec("OLLAMA_AGENT_DISABLE_DELEGATE", "TUI / AGENT (lama)",
		"Disable the delegate tool (sub-agent spawn/pause/feed/stop)", "1",
		"Disable the delegate tool (sub-agent spawn/pause/feed/stop). Enabled by default.",
		strVar("OLLAMA_AGENT_DISABLE_DELEGATE")),
	spec("OLLAMA_AGENT_DISABLE_NEW_CONTEXT", "TUI / AGENT (lama)",
		"Disable the new_context tool (model drops its own context and continues with a fresh message)", "1",
		"Disable the new_context tool. When enabled (default) the model can clear the\nwhole conversation and continue in the same TUI session with a new message,\nso every new task starts from an empty context.",
		strVar("OLLAMA_AGENT_DISABLE_NEW_CONTEXT")),
	spec("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "TUI / AGENT (lama)",
		"Pre-compaction warning to the model: save knowledge / call new_context (default ON)", "1",
		"When on (default) the model gets a real user message in the main dialog once the\nprompt crosses the compaction threshold minus ~8k tokens of margin: compaction will\nrun soon (a fresh summarizer will compress the history); the model may save what\nmatters to disk and call new_context, or ignore it and wait for the hard compaction.\nThe warning is sent at most once per episode; without the new_context tool a\nshortened variant (no tool offer) is sent. The post-compaction summary is not\nmodified. Set 0|false|no|off to disable.",
		strVar("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT")),
	spec("OLLAMA_AGENT_TOOL_ALARM", "TUI / AGENT (lama)",
		"Alarm tool switch: 1 = enabled, 0 = disabled (default ON)", "1",
		"Enables the alarm tool. When on (default) the model can call `alarm` to schedule its own message + delay, finish working, and receive the message back after the interval (TUI delivers it once the agent is idle; retries while busy). Set 0|false|no|off to disable.",
		strVar("OLLAMA_AGENT_TOOL_ALARM")),
	spec("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "TUI / AGENT (lama)",
		"Image flood guard: keep images on the newest N history messages (default 8, 0 = off)", "8",
		"Caps how many image-bearing messages in the agent run history keep their\nimages. Older ones lose their images and get a '[image removed from history]'\nmarker; the files stay on disk so the model can re-view them via view_image.\nBounds per-step upload size and prevents llama.cpp mtmd from re-encoding every\nhistorical image after a context cache miss (multi-minute stalls, incident\n2026-12-09). Set 0 to disable pruning entirely.",
		func() any { return MaxHistoryImages() }),
	spec("OLLAMA_AGENT_EST_IMAGE_TOKENS", "TUI / AGENT (lama)",
		"Vision tokens one attached image counts as in the compactor estimate (default 512, 0 = off)", "512",
		"Adds a fixed per-image token charge to the compaction/compactor estimate.\nThe estimator normally ignores Images entirely (raw bytes make JSON estimates\nunreliable), so image-heavy runs look far smaller than they are and auto-\ncompaction fires too late: the server then re-encodes many screenshots after a\ncache miss and stalls for minutes (incident 2026-12-10). Each attached image in\nthe history is counted as this many tokens. Tune per model; 0 disables the charge.",
		func() any { return EstImageTokens() }),
	spec("OLLAMA_AGENT_COMPACT_AT_TOKENS", "TUI / AGENT (lama)",
		"Absolute prompt-size ceiling for auto-compaction in tokens (default 0 = off)", "150000",
		"Clamps the auto-compaction threshold: compaction fires once the estimate OR\nthe real PromptEvalCount reaches min(tier fraction * context window, ceiling).\nThe tier-based window math can sit far above what a multimodal prompt eval can\nactually afford — with images in history every cache miss re-encodes everything\nand stalls llama.cpp for minutes before dying (incident 2026-12-10: ~170k-token\nprompt, low LCP similarity, HTTP 500 after 6+ minutes). Tool-output budgets and\nthe TUI context indicator follow the same clamp so they never diverge. Set 0 to\ndisable (pure window-based behavior, same as upstream).",
		func() any { return CompactAtTokens() }),
	spec("OLLAMA_AGENT_STALL_TIMEOUT_SEC", "TUI / AGENT (lama)",
		"Cancel a chat request that streams nothing for this many seconds, then retry (default 600, 0 = off)", "600",
		"Watchdog for single streaming requests from the agent/TUI: if the server\nsends no chunk at all within this window (a stuck or over-long prompt eval),\nthe client cancels the request instead of hanging forever. Complements the\nretry counter below. 0 disables the watchdog.",
		func() any { return StallTimeoutSec() }),
	spec("OLLAMA_AGENT_STALL_RETRIES", "TUI / AGENT (lama)",
		"How many times to retry a stalled or transport-failed chat request (default 2, 0 = off)", "2",
		"Client.Chat resends the same request up to N times when it was canceled by\nthe stall watchdog or failed with a transport/server-side error before any\nresponse chunk arrived (e.g. HTTP 500 after a long prompt eval). Keeps an\nunattended multi-hour run alive instead of dying on one bad round.",
		func() any { return StallRetries() }),
	spec("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", "TUI / AGENT (lama)",
		"Downscale view_image attachments so the longest side is at most this many px (default 1568, 0 = original size)", "1568",
		"view_image reads the file as-is today; a 4K screenshot can weigh tens of\nMB and cost thousands of vision tokens. When larger than this value, the\nlongest side is downscaled (nearest-neighbor via image.Resize) before attaching,\nboundsing upload size and mtmd encode time. Only images decode cleanly are\ntouched; anything else passes through unchanged. 0 disables downscaling.",
		func() any { return ViewImageMaxDim() }),
	spec("OLLAMA_AGENT_TOOL_VIEW_VIDEO", "TUI / AGENT (lama)",
		"View_video tool switch: 1 = enabled, 0 = disabled (default ON)", "1",
		"Enables the view_video tool. When on (default) a video-capable model can call `view_video` to record a short screen clip (ffmpeg x11grab) or load a video file and watch it via llama.cpp mtmd input_video. Only registered for models with the video capability (vision projector + ffmpeg in PATH); hidden for other models like view_image is for non-vision models. Set 0|false|no|off to disable.",
		strVar("OLLAMA_AGENT_TOOL_VIEW_VIDEO")),
	spec("OLLAMA_AGENT_VIDEO_FPS", "TUI / AGENT (lama)",
		"Recording fps for view_video screen clips (default 5)", "5",
		"Frame rate of ffmpeg x11grab recordings for view_video. llama.cpp mtmd resamples server-side to --video-fps (default 5); a 2s clip at 5 fps is 10 frames.",
		func() any { return VideoFPS() }),
	spec("OLLAMA_AGENT_VIDEO_DURATION_SEC", "TUI / AGENT (lama)",
		"Default recording duration in seconds for view_video (default 2)", "2",
		"How long view_video records the screen by default (seconds). Short clips (1.5-2s) keep the model seeing motion without flooding the context; only the latest video stays in history.",
		func() any { return VideoDurationSec() }),
		spec("OLLAMA_AGENT_TOOL_CLICK", "TUI / AGENT (lama)",
		"Click tools switch: 1 = enabled, 0 = disabled (default ON)", "1",
		"Enables `screenshot`, `zoom` and `click` tools for vision models (xdotool in PATH). Coordinates are normalized (x_norm/y_norm 0..1) and converted to screen pixels by the tool, so downscaling never breaks clicks. Set 0|false|no|off to disable.",
		strVar("OLLAMA_AGENT_TOOL_CLICK")),
		spec("OLLAMA_AGENT_SCREENSHOT_MAX_DIM", "TUI / AGENT (lama)",
		"Cap longest side of screenshot attachments (default 1920, 0 = native)", "1920",
		"Bounds vision tokens for screenshot. Clicks use normalized coordinates, so the cap does not affect click accuracy. 0 = native resolution.",
		func() any { return ScreenshotMaxDim() }),
		spec("OLLAMA_AGENT_ZOOM_MAX_DIM", "TUI / AGENT (lama)",
		"Cap longest side of zoom crops (default 1920, 0 = no cap)", "1920",
		"Bounds vision tokens for zoom crops. Zoom crops are taken fresh from the screen, so small elements stay legible. 0 = no cap.",
		func() any { return ZoomMaxDim() }),
		spec("OLLAMA_AGENT_CLICK_VERIFY", "TUI / AGENT (lama)",
		"Attach a fresh screenshot after click (default 1)", "1",
		"When on, `click` returns a fresh screenshot after the click so the model can verify the UI changed. 0 disables the verification screenshot.",
		func() any { return ClickVerify() }),
		spec("OLLAMA_AGENT_CLICK_SETTLE_MS", "TUI / AGENT (lama)",
		"Wait after click before verify screenshot (default 400ms)", "400",
		"How long `click` waits after the xdotool click before capturing the verification screenshot, so the UI has time to react. 0 = no wait.",
		func() any { return ClickSettleMs() }),
		spec("OLLAMA_AGENT_TOOL_POINTER", "TUI / AGENT (lama)",
		"Pointer tools switch: 1 = enabled, 0 = disabled (default ON)", "1",
		"Enables `focus_window`, `windows`, `hover`, `type`, `key`, `scroll` and `drag` tools for vision models (xdotool/wmctrl in PATH). These give the model window focus, hover previews, typing, hotkeys, scrolling and dragging — the feedback needed to click browser tabs, Blender/Photoshop buttons reliably. Set 0|false|no|off to disable.",
		strVar("OLLAMA_AGENT_TOOL_POINTER")),
		spec("OLLAMA_AGENT_CLICK_FOCUS_FIRST", "TUI / AGENT (lama)",
		"Focus window under click point before clicking (default 1)", "1",
		"When on, `click` focuses the window under the target point before clicking, so a click on a background window does not miss. 0 disables the focus step.",
		func() any { return ClickFocusFirst() }),
		spec("OLLAMA_AGENT_HOVER_SETTLE_MS", "TUI / AGENT (lama)",
		"Wait after hover before preview screenshot (default 400ms)", "400",
		"How long `hover` waits after mousemove before capturing the preview screenshot, so tooltips/menus have time to appear. 0 = no wait.",
		func() any { return HoverSettleMs() }),
		spec("OLLAMA_AGENT_TOOL_HIBERNATE", "TUI / AGENT (lama)",
		"Hibernate tool switch: 1 = enabled, 0 = disabled (default ON)", "1",
		"Enables the hibernate tool. When on (default) the model can call `hibernate` to release its own VRAM/RAM: the tool writes a sleep-note snapshot under ~/.ollama/hibernate/, marks the running model as hibernated in `ollama ps`, schedules a detached watcher that later relaunches the agent TUI for the model with the parsed wake note as the first message (in tmux session hibernate-<ts> when tmux is available), and the TUI quits (like pressing ctrl+d twice). The relaunched session receives the parsed snapshot as its first message. Set 0|false|no|off to disable.",
		strVar("OLLAMA_AGENT_TOOL_HIBERNATE")),
		spec("OLLAMA_AGENT_TOOL_SEARCH_FILES", "TUI / AGENT (lama)",
			"Search_files tool switch: 1 = enabled, 0 = disabled (default ON)", "1",
			"Enables the search_files tool (ripgrep text search across files). When on (default) the model can call `search_files` to search code, configs and docs by regex pattern, with limit/offset paging and files_only mode. Set 0|false|no|off to disable (the tool is then not registered at all).",
			strVar("OLLAMA_AGENT_TOOL_SEARCH_FILES")),
		spec("OLLAMA_AGENT_SEARCH_FILES_DEFAULT_LIMIT", "TUI / AGENT (lama)",
			"Default limit for search_files when the model passes no limit (default 25)", "25",
			"How many matching lines search_files returns by default when the model omits the `limit` argument (default 25, preserving prior behaviour). Per-call `limit`/`offset` still override it. 0 falls back to 25 in the tool.",
			func() any { return SearchFilesDefaultLimit() }),
	spec("OLLAMA_KNOWLEDGE_AUTOINDEX", "TUI / AGENT (lama)",
		"Re-index the memory catalog before each memory_search call", "1",
		"Auto-indexing of the RAG memory catalog (~/.ollama/knowledge/) before the\nmemory_search tool runs. Default ON: the index is refreshed on every search so\nresults are always up to date (replaces manual 'i' re-index from the Knowledge\nmenu). Set 0|no|off|false to skip indexing and reuse the existing index.",
		strVar("OLLAMA_KNOWLEDGE_AUTOINDEX")),
	spec("OLLAMA_BASH_PERSONAL", "TUI / AGENT (lama)",
		"Personal bash profile (rc.sh sourcing + aliases); set off|no|0|false for plain bash", "off",
		"Disable the personal bash profile (rc.sh sourcing + alias promotion + history).\nSet to off|no|0|false for plain bash without ~/.ollama/agent/rc.sh.",
		strVar("OLLAMA_BASH_PERSONAL")),
	spec("OLLAMA_SKILLS", "TUI / AGENT (lama)",
		"Only skills directory for the agent (default ~/.ollama/skills)", "/home/user/.ollama/skills",
		"Only skills directory for the agent.",
		strVar("OLLAMA_SKILLS")),
	spec("OLLAMA_EDITOR", "TUI / AGENT (lama)",
		"Path to editor for interactive prompt editing (Ctrl+G)", "vim",
		"Editor used by Ctrl+G prompt editing.",
		func() any { return Editor() }),
	spec("OLLAMA_NOHISTORY", "TUI / AGENT (lama)",
		"Do not preserve readline history", "1",
		"Do not keep readline history.",
		func() any { return NoHistory() }),

	// --- SCHEDULING -------------------------------------------------------
	spec("OLLAMA_SCHED_SPREAD", "SCHEDULING",
		"Always schedule model across all GPUs", "1",
		"Always spread a model across all GPUs.",
		func() any { return SchedSpread() }),

	// --- NETWORK / PROXY --------------------------------------------------
	spec("HTTP_PROXY", "NETWORK / PROXY",
		"HTTP proxy", "http://proxy.local:3128",
		"HTTP proxy for model pulls behind a corporate firewall.\nLowercase variants are honoured as well on Linux/macOS.",
		strVar("HTTP_PROXY")),
	spec("HTTPS_PROXY", "NETWORK / PROXY",
		"HTTPS proxy", "http://proxy.local:3128", "",
		strVar("HTTPS_PROXY")),
	spec("NO_PROXY", "NETWORK / PROXY",
		"No proxy", "127.0.0.1,localhost", "",
		strVar("NO_PROXY")),
	spec("http_proxy", "NETWORK / PROXY",
		"HTTP proxy", "http://proxy.local:3128",
		"Windows environment variables are case-insensitive, so the lowercase\nduplicates below are only shown on Linux/macOS.",
		strVar("http_proxy"), "windows"),
	spec("https_proxy", "NETWORK / PROXY", "HTTPS proxy", "http://proxy.local:3128", "",
		strVar("https_proxy"), "windows"),
	spec("no_proxy", "NETWORK / PROXY", "No proxy", "127.0.0.1,localhost", "",
		strVar("no_proxy"), "windows"),
}

// appliesToOS reports whether the spec is meaningful on the current OS.
func (s VarSpec) appliesToOS() bool {
	for _, skip := range s.SkipOS {
		if skip == runtime.GOOS {
			return false
		}
	}
	return true
}

// Specs returns the registry entries that apply to the current OS, in the
// canonical order (the order used by the TUI table and the env-file reference).
func Specs() []VarSpec {
	out := make([]VarSpec, 0, len(specRegistry))
	for _, s := range specRegistry {
		if s.appliesToOS() {
			out = append(out, s)
		}
	}
	return out
}

// FindSpec returns the registry entry for name.
func FindSpec(name string) (VarSpec, bool) {
	for _, s := range specRegistry {
		if s.Name == name {
			return s, true
		}
	}
	return VarSpec{}, false
}

// EnvFileTemplate renders the reference env file from the registry: every
// variable appears commented out, grouped by section, with its sample value.
func EnvFileTemplate() string {
	var b strings.Builder
	b.WriteString(`# =====================================================================
# Ollama — environment reference (recreated by TUI → Service)
#
# Priority: ~/.ollama/env  >  process env  >  /etc/ollama/env
# This file overrides the system file, so it ships fully commented out:
# uncomment a line to activate it. Nothing here changes behaviour yet.
#
# Format: KEY=VALUE, one per line. Comments must be whole lines (no
# inline comments). Quotes around values are stripped.
#
# This file is GENERATED from envconfig/registry.go — do not hand-edit the
# list of variables in the template, add a VarSpec there instead.
#
# RULE (single source of truth): when you add or change a global variable,
# register it ONCE as a VarSpec in envconfig/registry.go, then make sure an
# ACTIVE copy lives in BOTH env files — this user reference (~/.ollama/env)
# and the system config (/etc/ollama/env). Never declare a variable only in
# a shell rc file or a systemd drop-in: those layers are invisible to the TUI.
# Verify it took effect in the built-in table:
#   TUI → Service (menu item 3) → Effective env vars (sub-item 2)
# — every registered var must show there with its effective value and the
# winning source layer ([~/.ollama/env] / [process env] / [/etc/ollama/env]).
# =====================================================================
`)

	for _, sec := range sectionOrder {
		var lines []string
		for _, s := range Specs() {
			if s.Section != sec.title {
				continue
			}
			for _, c := range s.Comment {
				lines = append(lines, "# "+c)
			}
			lines = append(lines, fmt.Sprintf("# %s=%s", s.Name, s.Sample))
			lines = append(lines, "")
		}
		if len(lines) == 0 {
			continue
		}
		b.WriteString("\n# ---------------------------------------------------------------------\n")
		b.WriteString("# " + sec.title + "\n")
		if sec.caption != "" {
			b.WriteString("# " + sec.caption + "\n")
		}
		b.WriteString("# ---------------------------------------------------------------------\n\n")
		b.WriteString(strings.Join(lines, "\n"))
	}
	return b.String()
}
