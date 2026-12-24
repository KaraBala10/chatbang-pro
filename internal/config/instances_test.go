package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInstanceProfileDirBesideMainProfile(t *testing.T) {
	base := "/home/karabala/chatbang/profile_data"
	got := instanceProfileDir(base, 2)
	want := "/home/karabala/chatbang/instances/2/profile_data"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRunningInstanceCountPrunesDeadPID(t *testing.T) {
	dir := t.TempDir()
	dead := InstanceRecord{Slot: 0, PID: 999999, Profile: filepath.Join(dir, "profile"), StartedAt: 1}
	if err := writeInstanceRegistry(dir, []InstanceRecord{dead}); err != nil {
		t.Fatal(err)
	}
	count, err := RunningInstanceCount(dir)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("count = %d, want 0", count)
	}
}

func TestEnsureInstanceProfileSeedsCookies(t *testing.T) {
	stateDir := t.TempDir()
	baseProfile := filepath.Join(stateDir, "main")
	instProfile := instanceProfileDir(baseProfile, 1)
	if err := os.MkdirAll(filepath.Join(baseProfile, "Default"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseProfile, "Default", "Cookies"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureInstanceProfile(baseProfile, instProfile); err != nil {
		t.Fatalf("ensureInstanceProfile: %v", err)
	}
	if err := OpenProfile(instProfile); err != nil {
		t.Fatalf("OpenProfile: %v", err)
	}
}

func TestAcquireChatProfileUsesMainThenExtraSlot(t *testing.T) {
	stateDir := t.TempDir()
	baseProfile := filepath.Join(stateDir, "main")
	if err := os.MkdirAll(filepath.Join(baseProfile, "Default"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseProfile, "Default", "Cookies"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	first, err := AcquireChatProfile(stateDir, baseProfile)
	if err != nil {
		t.Fatal(err)
	}
	if first.Slot() != 0 || first.ProfileDir() != baseProfile {
		t.Fatalf("first = slot %d profile %q", first.Slot(), first.ProfileDir())
	}

	second, err := AcquireChatProfile(stateDir, baseProfile)
	if err != nil {
		t.Fatal(err)
	}
	if second.Slot() != 1 {
		t.Fatalf("second slot = %d, want 1", second.Slot())
	}
	if second.ProfileDir() == baseProfile {
		t.Fatal("second instance should not reuse main profile")
	}
	if !fileExists(filepath.Join(second.ProfileDir(), "Default", "Cookies")) {
		t.Fatal("expected seeded cookies in extra profile")
	}

	count, err := RunningInstanceCount(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}

	first.Release()
	second.Release()
	count, err = RunningInstanceCount(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("count after release = %d, want 0", count)
	}
}

func TestInstancePIDAliveCurrentProcess(t *testing.T) {
	if !instancePIDAlive(os.Getpid()) {
		t.Fatal("current pid should be alive")
	}
}

func TestEnsureInstanceProfileRefreshesNewerLogin(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "main")
	inst := instanceProfileDir(base, 1)
	write := func(profile, body string, age time.Duration) {
		t.Helper()
		path := filepath.Join(profile, "Default", "Cookies")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		if err := ensureInstanceProfile(base, inst); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(filepath.Join(inst, "Default", "Cookies"))
		if string(got) != want {
			t.Fatalf("cookies = %q, want %q", got, want)
		}
	}
	write(base, "first", 3*time.Hour)
	check("first")
	write(inst, "own", 2*time.Hour)
	check("own")
	write(base, "relogin", time.Hour)
	check("relogin")
}

func TestAcquireChatProfileReportsMissingSetup(t *testing.T) {
	stateDir := t.TempDir()
	base := filepath.Join(stateDir, "main")
	if _, err := AcquireChatProfile(stateDir, base); err != nil {
		t.Fatal(err)
	}
	_, err := AcquireChatProfile(stateDir, base)
	if err == nil || !strings.Contains(err.Error(), "--config") {
		t.Fatalf("err = %v, want the setup hint", err)
	}
}
