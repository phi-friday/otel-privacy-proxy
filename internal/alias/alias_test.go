package alias_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/alias"
)

// helperHome makes the test binary load a key and print an alias, so tests can use separate processes.
const helperHome = "ALIAS_TEST_HOME"

func TestMain(m *testing.M) {
	home := os.Getenv(helperHome)
	if home == "" {
		os.Exit(m.Run())
	}
	if os.Getenv("ALIAS_TEST_UMASK") != "" {
		syscall.Umask(0o400)
	}
	pseudonym, err := alias.Load(home)
	if err != nil {
		os.Exit(1)
	}
	_, _ = os.Stdout.WriteString(pseudonym("tool", "Read"))
	os.Exit(0)
}

func helper(t *testing.T, home string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0])
	cmd.Env = append([]string{helperHome + "=" + home}, env...)
	return cmd
}

func load(t *testing.T, home string) func(kind, name string) string {
	t.Helper()
	pseudonym, err := alias.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	return pseudonym
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func keyDirectory(t *testing.T, home string) string {
	t.Helper()
	directory := filepath.Join(home, ".config", "otel-privacy-proxy")
	must(t, os.MkdirAll(directory, 0o700))
	return directory
}

func assertRejected(t *testing.T, home string) {
	t.Helper()
	_, err := alias.Load(home)
	if !errors.Is(err, alias.ErrKey) {
		t.Fatalf("Load() error = %v, want ErrKey", err)
	}
	if strings.Contains(err.Error(), home) {
		t.Errorf("error discloses the path: %v", err)
	}
}

func assertEntries(t *testing.T, directory string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	must(t, err)
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("entries = %q, want %q", got, want)
	}
}

func TestAliasesSeparateNamesAndKinds(t *testing.T) {
	home := t.TempDir()
	key := filepath.Join(keyDirectory(t, home), "alias.key")
	must(t, os.WriteFile(key, make([]byte, 32), 0o400))
	pseudonym := load(t, home)
	for _, test := range []struct{ kind, name, want string }{
		{"tool", "Read", "tool_813f3f807de9a628bc50d6c63bc63a2f"},
		{"service", "Read", "service_2309ff47a013753582dd4bdbfabe53a2"},
		{"tool", "Write", "tool_afd548d716721800233c3374a0a4e4a8"},
	} {
		if got := pseudonym(test.kind, test.name); got != test.want {
			t.Errorf("alias(%q, %q) = %q, want %q", test.kind, test.name, got, test.want)
		}
	}
	info, err := os.Lstat(key)
	must(t, err)
	if info.Mode() != 0o400 {
		t.Errorf("key mode changed to %v", info.Mode())
	}
}

func TestLoadRejectsUnsafeKeys(t *testing.T) {
	tests := map[string]func(t *testing.T, key string){
		"symlink": func(t *testing.T, key string) {
			target := filepath.Join(t.TempDir(), "target")
			must(t, os.WriteFile(target, make([]byte, 32), 0o600))
			must(t, os.Symlink(target, key))
		},
		"directory":      func(t *testing.T, key string) { must(t, os.Mkdir(key, 0o700)) },
		"group-readable": func(t *testing.T, key string) { must(t, os.WriteFile(key, make([]byte, 32), 0o640)) },
		"short":          func(t *testing.T, key string) { must(t, os.WriteFile(key, make([]byte, 31), 0o600)) },
		"long":           func(t *testing.T, key string) { must(t, os.WriteFile(key, make([]byte, 33), 0o600)) },
	}
	for name, create := range tests {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			create(t, filepath.Join(keyDirectory(t, home), "alias.key"))
			assertRejected(t, home)
		})
	}
}

func TestLoadRejectsUnsafeDirectories(t *testing.T) {
	for _, path := range []string{"", ".config", ".config/otel-privacy-proxy"} {
		t.Run("symlinked home/"+path, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			link := filepath.Join(home, path)
			target := filepath.Join(root, "target")
			must(t, os.Mkdir(target, 0o700))
			must(t, os.MkdirAll(filepath.Dir(link), 0o700))
			must(t, os.Symlink(target, link))
			assertRejected(t, home)
			assertRejected(t, home+"/")
			assertEntries(t, target)
		})
	}
	t.Run("group-writable", func(t *testing.T) {
		home := t.TempDir()
		must(t, os.Chmod(keyDirectory(t, home), 0o770))
		assertRejected(t, home)
	})
	t.Run("relative", func(t *testing.T) {
		t.Chdir(t.TempDir())
		assertRejected(t, "home")
		assertEntries(t, ".")
	})
	t.Run("parent traversal", func(t *testing.T) {
		home := t.TempDir()
		assertRejected(t, home+"/jump/..")
		assertEntries(t, home)
	})
}

func TestConcurrentFirstStartsShareOneKey(t *testing.T) {
	home := t.TempDir()
	outputs := make([]strings.Builder, 6)
	commands := make([]*exec.Cmd, len(outputs))
	for i := range commands {
		commands[i] = helper(t, home)
		commands[i].Stdout = &outputs[i]
		must(t, commands[i].Start())
	}
	for _, command := range commands {
		must(t, command.Wait())
	}
	want := load(t, home)("tool", "Read")
	if !regexp.MustCompile(`^tool_[0-9a-f]{32}$`).MatchString(want) {
		t.Errorf("alias = %q", want)
	}
	for i := range outputs {
		if got := outputs[i].String(); got != want {
			t.Errorf("process %d alias = %q, want %q", i, got, want)
		}
	}
	assertEntries(t, keyDirectory(t, home), "alias.key")
}

func TestFirstStartUnderRestrictiveUmask(t *testing.T) {
	home := t.TempDir()
	directory := keyDirectory(t, home)
	output, err := helper(t, home, "ALIAS_TEST_UMASK=1").Output()
	must(t, err)
	assertEntries(t, directory, "alias.key")
	info, err := os.Lstat(filepath.Join(directory, "alias.key"))
	must(t, err)
	if info.Mode() != 0o600 {
		t.Errorf("key mode = %v, want 0600", info.Mode())
	}
	if want := load(t, home)("tool", "Read"); string(output) != want {
		t.Errorf("alias = %q, want %q", output, want)
	}
}

func TestReplacingTheKeyChangesAliasesOnRestart(t *testing.T) {
	home := t.TempDir()
	original := load(t, home)
	before := original("tool", "Read")
	must(t, os.Remove(filepath.Join(keyDirectory(t, home), "alias.key")))
	after := load(t, home)("tool", "Read")
	if after == before {
		t.Error("alias survived a key replacement")
	}
	if original("tool", "Read") != before {
		t.Error("a running instance changed its key")
	}
}
