package envconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain isolates the whole package from real system env files so that
// legacy tests keep seeing a clean environment. The file-fallback behaviour
// itself is covered by TestVarFileFallback with fake directories.
func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "envconfig-test")
	if err != nil {
		panic(err)
	}
	// Isolate HOME so the real ~/.ollama/env never leaks into tests.
	os.Setenv("HOME", tmp)
	defer os.RemoveAll(tmp)
	setEnvFileDirsForTest(filepath.Join(tmp, "etc")) // empty dir: no system file
	os.Exit(m.Run())
}

// Fallback chain: ~/.ollama/env > process env > /etc/ollama/env.
func TestVarFileFallback(t *testing.T) {
	tmp, err := os.MkdirTemp("", "envconfig-var-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)

	sysDir := filepath.Join(tmp, "etc", "ollama")
	userHome := t.TempDir()
	for _, dir := range []string{sysDir, filepath.Join(userHome, ".ollama")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const sys = "from-system-file"
	const user = "from-user-file"
	writeEnvFile(t, filepath.Join(sysDir, "env"), map[string]string{
		"VORON_TEST_FILE_ENV": sys,
		"VORON_TEST_SYS_ONLY": sys,
	})
	writeEnvFile(t, filepath.Join(userHome, ".ollama", "env"), map[string]string{
		"VORON_TEST_FILE_ENV": user, // overrides system value
	})

	t.Setenv("HOME", userHome)
	setEnvFileDirsForTest(sysDir)

	// User file wins over both files AND the process env (canonical order).
	os.Setenv("VORON_TEST_FILE_ENV", "from-process")
	defer os.Unsetenv("VORON_TEST_FILE_ENV")
	if got := Var("VORON_TEST_FILE_ENV"); got != user {
		t.Errorf(`user-file priority: got %q, want %q`, got, user)
	}

	// Without a user-file entry the process env wins over the system file.
	os.Setenv("VORON_TEST_SYS_ONLY", "from-process")
	defer os.Unsetenv("VORON_TEST_SYS_ONLY")
	if got := Var("VORON_TEST_SYS_ONLY"); got != "from-process" {
		t.Errorf(`process-env priority: got %q, want "from-process"`, got)
	}

	// Unknown key stays empty.
	if got := Var("VORON_TEST_NO_SUCH_KEY"); got != "" {
		t.Errorf(`unknown key = %q, want ""`, got)
	}
}

// SourceOf reports the winning layer for a key with the same priority chain as Var.
func TestSourceOfPriority(t *testing.T) {
	tmp := t.TempDir()
	sysDir := filepath.Join(tmp, "etc", "ollama")
	userHome := t.TempDir()
	for _, dir := range []string{sysDir, filepath.Join(userHome, ".ollama")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeEnvFile(t, filepath.Join(sysDir, "env"), map[string]string{
		"VORON_SRC_ALL":  "sys",
		"VORON_SRC_PROC": "sys",
		"VORON_SRC_SYS":  "sys",
	})
	writeEnvFile(t, filepath.Join(userHome, ".ollama", "env"), map[string]string{
		"VORON_SRC_ALL":  "user",
		"VORON_SRC_USER": "user",
	})

	t.Setenv("HOME", userHome)
	setEnvFileDirsForTest(sysDir)
	defer resetCacheForTest()

	os.Setenv("VORON_SRC_PROC", "proc")
	defer os.Unsetenv("VORON_SRC_PROC")

	tests := []struct{ key, want string }{
		{"VORON_SRC_ALL", "~/.ollama/env"},   // user file beats process env and system file
		{"VORON_SRC_USER", "~/.ollama/env"},  // only in the user file
		{"VORON_SRC_PROC", "process env"},    // process env beats system file
		{"VORON_SRC_SYS", "/etc/ollama/env"}, // only in the system file
		{"VORON_SRC_NONE", ""},               // no layer sets it: built-in default applies
	}
	for _, tc := range tests {
		if got := SourceOf(tc.key); got != tc.want {
			t.Errorf("SourceOf(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
}

func writeEnvFile(t *testing.T, path string, kv map[string]string) {
	t.Helper()
	lines := "# comment line\n"
	for k, v := range kv {
		lines += k + "=" + v + "\n"
	}
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}
