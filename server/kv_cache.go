package server

import (
	"log/slog"
	"strings"

	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// [voron] Per-model K/V cache quantization.
//
// llama-server takes the two halves of the KV cache separately: --cache-type-k
// for keys, --cache-type-v for values. Each accepts f32, f16, bf16, q8_0, q4_0,
// q4_1, iq4_nl, q5_0, q5_1 (its own default: f16). Ollama exposes them as three
// Modelfile PARAMETERs / API options:
//
//	PARAMETER kv_cache_type   q4_0    # both halves at once (shorthand)
//	PARAMETER kv_cache_type_k q8_0    # keys only — wins over the shorthand
//	PARAMETER kv_cache_type_v f16     # values only — wins over the shorthand
//
// A model that sets none of them inherits OLLAMA_KV_CACHE_TYPE: llm.NewLlamaServer
// applies it when it spawns llama-server, and this package mirrors it so
// `ollama list` / `ollama ps` report the pair a model really runs with instead of
// an empty cell.

// kvCacheDefault is what llama-server falls back to when nothing at all — no
// Modelfile parameter, no OLLAMA_KV_CACHE_TYPE — asks for a cache type.
const kvCacheDefault = "f16"

// KVCacheTypes is one resolved K/V cache quantization pair. The two halves are
// independent: keys may run at high precision while values are cheaper.
type KVCacheTypes struct {
	K string
	V string
}

// String renders the pair the way `ollama list` / `ollama ps` print it, e.g.
// "q8_0/f16".
func (t KVCacheTypes) String() string {
	return t.K + "/" + t.V
}

// ResolveKVCacheTypes reduces a model's options to the pair llama-server is
// launched with: per-model values win, then OLLAMA_KV_CACHE_TYPE for whichever
// half was left unset, then kvCacheDefault.
func ResolveKVCacheTypes(opts api.Options) KVCacheTypes {
	k := normalizeKVCacheType(opts.KVCacheTypeK)
	v := normalizeKVCacheType(opts.KVCacheTypeV)

	shorthand := normalizeKVCacheType(opts.KVCacheType)
	if shorthand != "" && k == "" {
		k = shorthand
	}
	if shorthand != "" && v == "" {
		v = shorthand
	}

	env := normalizeKVCacheType(envconfig.KvCacheType())
	if k == "" {
		k = env
	}
	if v == "" {
		v = env
	}
	if k == "" {
		k = kvCacheDefault
	}
	if v == "" {
		v = kvCacheDefault
	}

	return KVCacheTypes{K: k, V: v}
}

// ResolveKVCacheTypesForModel resolves the pair from a model's stored manifest
// parameters — what `ollama list` reports for a model that is not running.
func ResolveKVCacheTypesForModel(params map[string]any) KVCacheTypes {
	return ResolveKVCacheTypes(OptionsFromParams(params))
}

// OptionsFromParams rebuilds an api.Options from a raw parameter map (a model's
// Modelfile parameters or a request's options). Unrecognized keys are dropped —
// FromMap warns about them and keeps going.
func OptionsFromParams(params map[string]any) api.Options {
	opts := api.DefaultOptions()
	if len(params) > 0 {
		if err := opts.FromMap(params); err != nil {
			slog.Debug("ignoring unparsable parameters while resolving the K/V cache type", "error", err)
		}
	}
	return opts
}

// NormalizeKVCacheType validates one cache type for llama-server and returns it
// in the spelling llama.cpp prints, or "" when nothing usable was given. An
// unusable value must never reach --cache-type-k/v as a hard load error: a typo
// in a Modelfile would otherwise stop that model from loading at all.
func NormalizeKVCacheType(s string) string { return normalizeKVCacheType(s) }

func normalizeKVCacheType(s string) string {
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
