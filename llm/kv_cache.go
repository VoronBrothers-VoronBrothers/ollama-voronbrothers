package llm

import (
	"log/slog"
	"strings"
)

// [voron] Per-model K/V cache quantization.
//
// llama-server takes the two halves of the KV cache separately: --cache-type-k
// for keys, --cache-type-v for values; each accepts f32, f16, bf16, q8_0, q4_0,
// q4_1, iq4_nl, q5_0, q5_1 (its own default: f16). This package normalizes one
// type string the same way server/kv_cache.go does for API reporting; the two
// must agree or `ollama ps` would lie about what a runner actually runs with.

// normalizeLlamaServerKVCacheType validates one cache type and returns it in
// llama.cpp's spelling, or "" when nothing usable was given ("unset here" —
// the caller falls back to OLLAMA_KV_CACHE_TYPE / f16). An unusable value is
// never passed through: an unsupported combination makes llama-server die at
// startup instead of falling back, so a Modelfile typo must not brick loading.
func normalizeLlamaServerKVCacheType(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "default", "none": // explicit "not chosen here"
		return ""
	case "f32", "fp32":
		return "f32"
	case "f16", "fp16", "half":
		return "f16"
	case "bf16":
		return "bf16"
	case "q8_0", "q8":
		return "q8_0"
	case "q4_0", "q4":
		return "q4_0"
	case "q4_1":
		return "q4_1"
	case "iq4_nl":
		return "iq4_nl"
	case "q5_0", "q5":
		return "q5_0"
	case "q5_1":
		return "q5_1"
	default:
		slog.Warn("unsupported K/V cache quantization type; keeping the fallback instead", "type", strings.TrimSpace(s))
		return ""
	}
}
