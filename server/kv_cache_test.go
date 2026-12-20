package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// isolatedKVEnv points envconfig at an empty temp HOME (no ~/.ollama/env file
// there) and resets its parsed-env cache, so the tests control the global
// OLLAMA_KV_CACHE_TYPE fallback via t.Setenv — without the machine's own
// ~/.ollama/env (higher priority, cached on first read) leaking in. Resetting
// again at cleanup re-reads the real HOME for subsequent tests.
func isolatedKVEnv(t *testing.T) {
	t.Helper()

	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ollama"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	envconfig.ResetCacheForTest()
	t.Cleanup(envconfig.ResetCacheForTest)
}

func TestNormalizeKVCacheType(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", ""},
		{"default", ""},
		{"none", ""},
		{"f32", "f32"},
		{"FP32", "f32"},
		{"fp16", "f16"},
		{"Half", "f16"},
		{"Q4_1", "q4_1"},
		{"q8", "q8_0"},
		{" q5 ", "q5_0"},
		{"iq4_nl", "iq4_nl"},
		// f8_e4m3 is accepted by the user's llama.cpp builds but not in
		// llama-server's documented set — normalize keeps it out (warn + "").
		{"f8_e4m3", ""},
		{"bogus", ""},
	}
	for _, tt := range tests {
		if got := NormalizeKVCacheType(tt.in); got != tt.want {
			t.Errorf("NormalizeKVCacheType(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestResolveKVCacheTypesPrecedence(t *testing.T) {
	isolatedKVEnv(t)

	// No parameter and no env → llama-server default.
	t.Run("default f16", func(t *testing.T) {
		got := ResolveKVCacheTypes(api.Options{})
		if got.K != "f16" || got.V != "f16" {
			t.Errorf("want f16/f16, got %s/%s", got.K, got.V)
		}
	})

	// Env fallback for a model that sets no parameters.
	t.Run("env fallback both halves", func(t *testing.T) {
		t.Setenv("OLLAMA_KV_CACHE_TYPE", "q4_1")
		got := ResolveKVCacheTypes(api.Options{})
		if got.K != "q4_1" || got.V != "q4_1" {
			t.Errorf("want q4_1/q4_1, got %s/%s", got.K, got.V)
		}
	})

	opts := api.Options{Runner: api.Runner{KVCacheType: "q4_0"}}
	if got := ResolveKVCacheTypes(opts); got.K != "q4_0" || got.V != "q4_0" {
		t.Errorf("shorthand should fill both halves, got %s/%s", got.K, got.V)
	}

	// Per-half values win over the shorthand; env only fills what's unset.
	t.Run("per-half wins over shorthand and env", func(t *testing.T) {
		t.Setenv("OLLAMA_KV_CACHE_TYPE", "q8_0")
		opts = api.Options{Runner: api.Runner{KVCacheType: "q4_1", KVCacheTypeK: "f16"}}
		got := ResolveKVCacheTypes(opts)
		if got.K != "f16" || got.V != "q4_1" {
			t.Errorf("want f16/q4_1, got %s/%s", got.K, got.V)
		}
	})

	t.Run("env fills only the unset half", func(t *testing.T) {
		t.Setenv("OLLAMA_KV_CACHE_TYPE", "q8_0")
		opts = api.Options{Runner: api.Runner{KVCacheTypeK: "f32"}}
		got := ResolveKVCacheTypes(opts)
		if got.K != "f32" || got.V != "q8_0" {
			t.Errorf("want f32/q8_0, got %s/%s", got.K, got.V)
		}

		opts = api.Options{Runner: api.Runner{KVCacheTypeV: "bf16"}}
		got = ResolveKVCacheTypes(opts)
		if got.K != "q8_0" || got.V != "bf16" {
			t.Errorf("want q8_0/bf16, got %s/%s", got.K, got.V)
		}
	})

	// Unusable values warn and fall through instead of bricking the load.
	t.Run("invalid types never reach llama-server", func(t *testing.T) {
		opts = api.Options{Runner: api.Runner{KVCacheTypeK: "bogus-type"}}
		got := ResolveKVCacheTypes(opts)
		if got.K != "f16" || got.V != "f16" {
			t.Errorf("want f16/f16 fallback, got %s/%s", got.K, got.V)
		}

		opts = api.Options{Runner: api.Runner{KVCacheTypeV: "q8_0", KVCacheTypeK: "bogus"}}
		if got := ResolveKVCacheTypes(opts); got.K != "f16" || got.V != "q8_0" {
			t.Errorf("want f16/q8_0, got %s/%s", got.K, got.V)
		}
	})

	opts = api.Options{Runner: api.Runner{KVCacheTypeV: "q5_0"}}
	if got := ResolveKVCacheTypes(opts); got.V != "q5_0" {
		t.Errorf("want q5_0 for V, got %s", got.V)
	}
}

// The env fallback in llm.NewLlamaServer normalizes OLLAMA_KV_CACHE_TYPE with
// the same list (llm.normalizeLlamaServerKVCacheType mirrors this file's), so a
// ps-reported alias can never reach --cache-type-k/v verbatim — llama-server
// would die at startup on an unsupported spelling.
func TestEnvFallbackAliasNormalizesForRunnerFlags(t *testing.T) {
	// Isolate the machine env: the real ~/.ollama/env may set
	// OLLAMA_KV_CACHE_TYPE (e.g. q4_1), which takes priority over process
	// env in envconfig and would break the alias-normalization assertions.
	isolatedKVEnv(t)
	for _, in := range []string{"Q8", " q4_1 ", "HALF", "FP32"} {
		t.Setenv("OLLAMA_KV_CACHE_TYPE", in)
		envconfig.ResetCacheForTest()
		resolved := ResolveKVCacheTypes(api.DefaultOptions()) // env fallback path
		normed := NormalizeKVCacheType(in)
		if normed == "" || resolved.K != normed {
			t.Fatalf("OLLAMA_KV_CACHE_TYPE=%q: llm-path would pass %q (llama-server rejects) but env resolves to %q", in, normed, resolved.K)
		}
	}
}

func TestResolveKVCacheTypesForModel(t *testing.T) {
	isolatedKVEnv(t)
	t.Setenv("OLLAMA_KV_CACHE_TYPE", "q8_0")

	params := map[string]any{
		"kv_cache_type_k": "q4_1",
		"kv_cache_type_v": "f16",
	}
	if got := ResolveKVCacheTypesForModel(params); got.K != "q4_1" || got.V != "f16" {
		t.Errorf("want q4_1/f16 from parameters, got %s/%s", got.K, got.V)
	}

	// Empty/absent parameters → env fallback.
	if got := ResolveKVCacheTypesForModel(nil); got.K != "q8_0" || got.V != "q8_0" {
		t.Errorf("want q8_0/q8_0 from env, got %s/%s", got.K, got.V)
	}

	// Unrecognized keys are ignored without failing resolution.
	got := ResolveKVCacheTypesForModel(map[string]any{"temperature": float64(0), "kv_cache_type_k": 5})
	if got.K != "q8_0" || got.V != "q8_0" {
		t.Errorf("want q8_0/q8_0 fallback with unrelated parameters, got %s/%s", got.K, got.V)
	}

	// Shorthand parameter fills both halves.
	got = ResolveKVCacheTypesForModel(map[string]any{"kv_cache_type": "q4_1"})
	if got.K != "q4_1" || got.V != "q4_1" {
		t.Errorf("want q4_1/q4_1 from shorthand, got %s/%s", got.K, got.V)
	}
}

func TestKVCacheTypesString(t *testing.T) {
	if got := (KVCacheTypes{K: "q4_1", V: "f16"}).String(); got != "q4_1/f16" {
		t.Errorf("want q4_1/f16, got %s", got)
	}
}
