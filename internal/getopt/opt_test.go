package getopt

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func resetEnv() {
	os.Unsetenv("SFG_PORT")
	os.Unsetenv("SFG_DISCOVER")
	os.Unsetenv("SFG_DEBUG_DELAY_MS")
	os.Unsetenv("SFG_PROFILE")
	os.Unsetenv("SFG_HTTP_CACHE")
	os.Unsetenv("SFG_CACHE_PRELOAD")
	os.Unsetenv("SEPG_SESSION_SECRET")
	os.Unsetenv("SEPG_SESSION_SECURE")
	os.Unsetenv("SEPG_SESSION_HTTPONLY")
	os.Unsetenv("SEPG_SESSION_MAX_AGE")
	os.Unsetenv("SEPG_SESSION_SAMESITE")
	os.Unsetenv("SFG_LOG_LEVEL")
}

func resetFlags() {
	// Do NOT replace flag.CommandLine: flag.Parsed() is false on a fresh set, which breaks testing.Verbose under -count>1 on the second pass.
	os.Args = []string{"cmd"}
}

// validTestSecret is a 32+ byte session secret for tests that don't test secret validation itself.
const validTestSecret = "test-secret-with-at-least-32-bytes-long!!"

func TestParse_NegativeDelayCoerced(t *testing.T) {
	resetEnv()
	resetFlags()
	t.Setenv("SEPG_SESSION_SECRET", validTestSecret)
	os.Args = []string{"cmd", "-debug-delay-ms=-10"}
	opt := Parse()
	if opt.DebugDelayMS.Int != 0 {
		t.Fatalf("expected coerced debugDelayMS 0, got %d", opt.DebugDelayMS.Int)
	}
}

func TestParse_LogLevel_InvalidExits(t *testing.T) {
	resetEnv()
	resetFlags()
	t.Setenv("SEPG_SESSION_SECRET", validTestSecret)
	os.Args = []string{"cmd", "-log-level=verbose"}

	oldExit := getUsageExit()
	defer func() { setUsageExit(oldExit) }()

	var exitMsg string
	setUsageExit(func(msg string) {
		exitMsg = msg
		panic(msg)
	})

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected usageExit panic for invalid log level")
		}
	}()

	_ = Parse()
	if exitMsg == "" || !strings.Contains(exitMsg, "log level") {
		t.Fatalf("expected log level error in exit message, got %q", exitMsg)
	}
}

func TestParse_LogLevel_InvalidEnvExits(t *testing.T) {
	resetEnv()
	resetFlags()
	t.Setenv("SEPG_SESSION_SECRET", validTestSecret)
	t.Setenv("SFG_LOG_LEVEL", "verbose")

	oldExit := getUsageExit()
	defer func() { setUsageExit(oldExit) }()

	var exitMsg string
	setUsageExit(func(msg string) {
		exitMsg = msg
		panic(msg)
	})

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected usageExit panic for invalid SFG_LOG_LEVEL")
		}
	}()

	_ = Parse()
	if exitMsg == "" || !strings.Contains(exitMsg, "SFG_LOG_LEVEL") {
		t.Fatalf("expected SFG_LOG_LEVEL error in exit message, got %q", exitMsg)
	}
}

func TestParse_HelpFlagExitsZero(t *testing.T) {
	resetEnv()
	resetFlags()
	t.Setenv("SEPG_SESSION_SECRET", validTestSecret)
	os.Args = []string{"tmp/main", "-h"}

	oldOsExit := getOsExit()
	defer func() { setOsExit(oldOsExit) }()

	exitCode := -1
	setOsExit(func(code int) {
		exitCode = code
		panic("exit")
	})

	stderr := captureStderr(t, func() {
		defer func() { _ = recover() }()
		_ = Parse()
	})

	if exitCode != 0 {
		t.Fatalf("expected exit code 0 for -h, got %d", exitCode)
	}
	if strings.Contains(stderr, "Error:") {
		t.Fatalf("help must not print Error line, got stderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "-log-level") {
		t.Fatalf("expected flag list in help output, got stderr:\n%s", stderr)
	}
	if strings.Count(stderr, "Usage of") != 1 {
		t.Fatalf("expected exactly one Usage header, got %d in:\n%s", strings.Count(stderr, "Usage of"), stderr)
	}
}

func TestParse_HelpLongFlagExitsZero(t *testing.T) {
	resetEnv()
	resetFlags()
	t.Setenv("SEPG_SESSION_SECRET", validTestSecret)
	os.Args = []string{"tmp/main", "-help"}

	oldOsExit := getOsExit()
	defer func() { setOsExit(oldOsExit) }()

	exitCode := -1
	setOsExit(func(code int) {
		exitCode = code
		panic("exit")
	})

	stderr := captureStderr(t, func() {
		defer func() { _ = recover() }()
		_ = Parse()
	})

	if exitCode != 0 {
		t.Fatalf("expected exit code 0 for -help, got %d", exitCode)
	}
	if strings.Contains(stderr, "Error:") {
		t.Fatalf("help must not print Error line, got stderr:\n%s", stderr)
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	oldStderr := os.Stderr
	os.Stderr = w
	defer func() {
		os.Stderr = oldStderr
		_ = w.Close()
	}()

	fn()

	_ = w.Close()
	var buf strings.Builder
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String()
}

// Phase 1.1: getExecutableDir tests
func TestGetExecutableDir(t *testing.T) {
	// Cannot use t.Parallel() - os.Executable() may access os.Args[0]

	dir, err := getExecutableDir()
	if err != nil {
		t.Fatalf("getExecutableDir failed: %v", err)
	}

	// Should return non-empty string
	if dir == "" {
		t.Error("expected non-empty directory, got empty string")
	}

	// Should be a valid directory
	info, err := os.Stat(dir)
	if err != nil {
		t.Errorf("directory does not exist or cannot be accessed: %v", err)
	}
	if !info.IsDir() {
		t.Errorf("path is not a directory: %s", dir)
	}
}

// Phase 1.2: getPlatformConfigDir tests
func TestGetPlatformConfigDir_Unix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test for Unix systems only")
	}

	t.Setenv("HOME", "/home/testuser")

	dir, err := getPlatformConfigDir()
	if err != nil {
		t.Fatalf("getPlatformConfigDir failed: %v", err)
	}

	expected := filepath.Join("/home/testuser", ".config", "sfpg")
	if dir != expected {
		t.Errorf("expected %q, got %q", expected, dir)
	}
}

func TestGetPlatformConfigDir_NoHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("APPDATA", "")

	dir, err := getPlatformConfigDir()
	if err == nil {
		t.Errorf("expected error when HOME/APPDATA not set, got nil")
	}
	if dir != "" {
		t.Errorf("expected empty string on error, got %q", dir)
	}
}

// Phase 1.4: FindConfigFiles tests
func TestFindConfigFiles_None(t *testing.T) {
	t.Setenv("HOME", "/nonexistent/home/path")
	t.Setenv("APPDATA", "/nonexistent/appdata")

	files, err := FindConfigFiles()
	if err != nil {
		t.Fatalf("FindConfigFiles failed: %v", err)
	}

	if len(files) != 2 {
		t.Errorf("expected 2 config file paths, got %d", len(files))
	}
}

// Phase 3.1: validateOpt tests
func TestValidateOpt_ValidPort(t *testing.T) {
	t.Parallel()

	ports := []int{1, 80, 8080, 65535}

	for _, p := range ports {
		t.Run(fmt.Sprintf("port_%d", p), func(t *testing.T) {
			t.Parallel()
			opt := Opt{
				Port:          OptInt{Int: p, IsSet: true},
				DebugDelayMS:  OptInt{Int: 0, IsSet: true},
				SessionSecret: OptString{String: validTestSecret, IsSet: true},
			}
			if err := validateOpt(&opt); err != nil {
				t.Fatalf("expected valid port %d, got error: %v", p, err)
			}
		})
	}
}

func TestValidateOpt_InvalidPort_TooLow(t *testing.T) {
	t.Parallel()

	opt := Opt{
		Port:          OptInt{Int: 0, IsSet: true},
		SessionSecret: OptString{String: validTestSecret, IsSet: true},
	}
	err := validateOpt(&opt)

	if err == nil {
		t.Fatal("expected error for port 0")
	}
	if !strings.Contains(err.Error(), "port") {
		t.Errorf("expected error to mention 'port', got: %v", err)
	}
}

func TestParse_IncrementETag(t *testing.T) {
	resetEnv()
	resetFlags()
	t.Setenv("SEPG_SESSION_SECRET", validTestSecret)

	tests := []struct {
		name     string
		args     []string
		wantSet  bool
		wantBool bool
	}{
		{
			name:     "flag not provided",
			args:     []string{"cmd"},
			wantSet:  false,
			wantBool: false,
		},
		{
			name:     "flag provided",
			args:     []string{"cmd", "-increment-etag"},
			wantSet:  true,
			wantBool: true,
		},
		{
			name:     "flag with other flags",
			args:     []string{"cmd", "-port", "9090", "-increment-etag"},
			wantSet:  true,
			wantBool: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetFlags()
			os.Args = tt.args
			opt := Parse()

			if opt.IncrementETag.IsSet != tt.wantSet {
				t.Errorf("IncrementETag.IsSet = %v, want %v", opt.IncrementETag.IsSet, tt.wantSet)
			}
			if opt.IncrementETag.Bool != tt.wantBool {
				t.Errorf("IncrementETag.Bool = %v, want %v", opt.IncrementETag.Bool, tt.wantBool)
			}
		})
	}
}

func TestValidateOpt_InvalidPort_TooHigh(t *testing.T) {
	t.Parallel()

	opt := Opt{
		Port:          OptInt{Int: 65536, IsSet: true},
		SessionSecret: OptString{String: validTestSecret, IsSet: true},
	}
	err := validateOpt(&opt)

	if err == nil {
		t.Fatal("expected error for port 65536")
	}
}

func TestValidateOpt_NegativeDebugDelay(t *testing.T) {
	t.Parallel()

	opt := Opt{
		Port:          OptInt{Int: 8080, IsSet: true},
		DebugDelayMS:  OptInt{Int: -100, IsSet: true},
		SessionSecret: OptString{String: validTestSecret, IsSet: true},
	}
	err := validateOpt(&opt)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if opt.DebugDelayMS.Int != 0 {
		t.Errorf("expected delay clamped to 0, got %d", opt.DebugDelayMS.Int)
	}
}

func TestValidateOpt_WeakSessionSecret_TooShort(t *testing.T) {
	t.Parallel()

	opt := Opt{
		Port:          OptInt{Int: 8080, IsSet: true},
		SessionSecret: OptString{String: "too-short", IsSet: true},
	}
	err := validateOpt(&opt)
	if err == nil {
		t.Fatal("expected error for session secret shorter than 32 bytes, got nil")
	}
	if !strings.Contains(err.Error(), "at least 32 bytes") {
		t.Errorf("expected error to mention 'at least 32 bytes', got: %v", err)
	}
}

func TestValidateOpt_WeakSessionSecret_Exact32(t *testing.T) {
	t.Parallel()

	// Exactly 32 bytes
	secret := "abcdefghijklmnopqrstuvwxyz123456"
	if len(secret) != 32 {
		t.Fatalf("expected test secret to be exactly 32 bytes, got %d", len(secret))
	}

	opt := Opt{
		Port:          OptInt{Int: 8080, IsSet: true},
		SessionSecret: OptString{String: secret, IsSet: true},
	}
	err := validateOpt(&opt)
	if err != nil {
		t.Errorf("expected no error for 32-byte secret, got: %v", err)
	}
}

func TestParse_SessionSecret_WeakSecretTriggersError(t *testing.T) {
	resetEnv()
	resetFlags()
	t.Setenv("SEPG_SESSION_SECRET", "short")

	oldExit := getUsageExit()
	defer setUsageExit(oldExit)

	var exitMsg string
	setUsageExit(func(msg string) {
		exitMsg = msg
		panic(msg)
	})

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected usageExit panic for weak session secret")
		}
		if !strings.Contains(exitMsg, "at least 32 bytes") {
			t.Fatalf("expected error message about minimum length, got: %s", exitMsg)
		}
	}()

	Parse()
}

// Phase 3.2: applyEnvVars tests
func TestApplyEnvVars_AllSet(t *testing.T) {
	t.Setenv("SFG_PORT", "9000")
	t.Setenv("SFG_DISCOVER", "false")
	t.Setenv("SFG_DEBUG_DELAY_MS", "50")
	t.Setenv("SFG_PROFILE", "cpu")
	t.Setenv("SFG_HTTP_CACHE", "true")

	opt := defaultOpt()
	applyEnvVars(&opt)

	if opt.Port.Int != 9000 {
		t.Errorf("expected port 9000, got %d", opt.Port.Int)
	}
	if opt.RunFileDiscovery.Bool != false {
		t.Error("expected discover false")
	}
	if opt.DebugDelayMS.Int != 50 {
		t.Errorf("expected debug delay 50, got %d", opt.DebugDelayMS.Int)
	}
	if opt.Profile.String != "cpu" {
		t.Errorf("expected profile cpu, got %q", opt.Profile.String)
	}
	if opt.EnableHTTPCache.Bool != true {
		t.Errorf("expected http-cache true, got %v", opt.EnableHTTPCache.Bool)
	}
}

func TestApplyEnvVars_Partial(t *testing.T) {
	t.Setenv("SFG_PORT", "9100")

	opt := defaultOpt()
	applyEnvVars(&opt)

	if opt.Port.Int != 9100 {
		t.Errorf("expected port 9100, got %d", opt.Port.Int)
	}
	if opt.RunFileDiscovery.Bool != false {
		t.Error("expected discover false (default zero value)")
	}
}

// Phase 3.3: applyCLIFlags tests
func TestApplyCLIFlags_AllSet(t *testing.T) {
	// Cannot use t.Parallel() - modifies global os.Args

	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	os.Args = []string{"prog", "-port", "9200", "-discover=false", "-debug-delay-ms", "75", "-profile", "cpu", "-http-cache=false"}

	opt := defaultOpt()
	if err := applyCLIFlags(&opt); err != nil {
		t.Fatalf("applyCLIFlags returned error: %v", err)
	}

	if opt.Port.Int != 9200 {
		t.Errorf("expected port 9200, got %d", opt.Port.Int)
	}
	if opt.RunFileDiscovery.Bool != false {
		t.Error("expected discover false")
	}
	if opt.DebugDelayMS.Int != 75 {
		t.Errorf("expected debug delay 75, got %d", opt.DebugDelayMS.Int)
	}
	if opt.Profile.String != "cpu" {
		t.Errorf("expected profile cpu, got %q", opt.Profile.String)
	}
	if opt.EnableHTTPCache.Bool != false {
		t.Errorf("expected http-cache false, got %v", opt.EnableHTTPCache.Bool)
	}
}

func TestApplyCLIFlags_DefaultsWhenNoArgs(t *testing.T) {
	// Cannot use t.Parallel() - modifies global os.Args

	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	os.Args = []string{"prog"}

	opt := defaultOpt()
	if err := applyCLIFlags(&opt); err != nil {
		t.Fatalf("applyCLIFlags returned error: %v", err)
	}

	if opt.Port.Int != defaultOpt().Port.Int {
		t.Errorf("expected default port, got %d", opt.Port.Int)
	}
}

func TestParse_SessionSecret_MissingTriggersError(t *testing.T) {
	resetEnv()
	resetFlags()

	oldExit := getUsageExit()
	defer func() { setUsageExit(oldExit) }()

	var exitMsg string
	setUsageExit(func(msg string) {
		exitMsg = msg
		panic(msg)
	})

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected usageExit panic when session secret is missing")
		}
		if !strings.Contains(exitMsg, "session secret is required: set SEPG_SESSION_SECRET") {
			t.Fatalf("expected error message about session-secret being required, got: %s", exitMsg)
		}
	}()

	Parse()
}

// TestParseBoolEnv_VariousInputs verifies parseBoolEnv correctly parses boolean values
func TestParseBoolEnv_VariousInputs(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
		wantErr  bool
	}{
		{"true", "true", true, false},
		{"false", "false", false, false},
		{"1", "1", true, false},
		{"0", "0", false, false},
		{"yes", "yes", true, false},
		{"no", "no", false, false},
		{"invalid", "invalid", false, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := parseBoolEnv(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseBoolEnv(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
				return
			}
			if result != tt.expected {
				t.Errorf("parseBoolEnv(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

// TestApplyEnvVars_MarksIsSet verifies applyEnvVars marks environment values as
// set (including the session secret) and leaves CLI-only options unset.
func TestApplyEnvVars_MarksIsSet(t *testing.T) {
	resetEnv()
	t.Setenv("SFG_PORT", "7777")
	t.Setenv("SEPG_SESSION_SECRET", "env-secret-with-at-least-32-bytes-long!!")

	opt := Opt{}
	applyEnvVars(&opt)

	if !opt.Port.IsSet || opt.Port.Int != 7777 {
		t.Errorf("expected Port.IsSet=true and Port.Int=7777, got IsSet=%v Int=%d", opt.Port.IsSet, opt.Port.Int)
	}
	if !opt.SessionSecret.IsSet || opt.SessionSecret.String != "env-secret-with-at-least-32-bytes-long!!" {
		t.Errorf("expected SessionSecret.IsSet=true and String=%q, got IsSet=%v String=%q", "env-secret-with-at-least-32-bytes-long!!", opt.SessionSecret.IsSet, opt.SessionSecret.String)
	}
	if opt.CacheBatchLoad.IsSet {
		t.Error("expected CacheBatchLoad not set since CLI flags were not parsed")
	}
}

// TestGetExecutableDir_Error verifies getExecutableDir returns an error when osExecutable fails.
func TestGetExecutableDir_Error(t *testing.T) {
	oldExec := getOsExecutable()
	defer setOsExecutable(oldExec)

	setOsExecutable(func() (string, error) {
		return "", errors.New("executable not found")
	})

	dir, err := getExecutableDir()
	if err == nil {
		t.Fatal("expected error from getExecutableDir, got nil")
	}
	if dir != "" {
		t.Errorf("expected empty directory on error, got %q", dir)
	}
}

// TestGetPlatformConfigDir_Windows verifies the Windows APPDATA branch.
func TestGetPlatformConfigDir_Windows(t *testing.T) {
	oldGOOS := getOsGOOS()
	defer setOsGOOS(oldGOOS)

	setOsGOOS(func() string { return "windows" })
	t.Setenv("APPDATA", `C:\Users\Test\AppData\Roaming`)
	t.Setenv("HOME", "")

	dir, err := getPlatformConfigDir()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	expected := filepath.Join(`C:\Users\Test\AppData\Roaming`, "sfpg")
	if dir != expected {
		t.Errorf("expected %q, got %q", expected, dir)
	}
}

// TestGetPlatformConfigDir_WindowsNoAppData verifies error when APPDATA is missing on Windows.
func TestGetPlatformConfigDir_WindowsNoAppData(t *testing.T) {
	oldGOOS := getOsGOOS()
	defer setOsGOOS(oldGOOS)

	setOsGOOS(func() string { return "windows" })
	t.Setenv("APPDATA", "")

	dir, err := getPlatformConfigDir()
	if err == nil {
		t.Fatal("expected error when APPDATA is not set, got nil")
	}
	if dir != "" {
		t.Errorf("expected empty directory on error, got %q", dir)
	}
	if !strings.Contains(err.Error(), "APPDATA") {
		t.Errorf("expected error to mention APPDATA, got %v", err)
	}
}

// TestApplyEnvVars_InvalidValues verifies usageExit is called for invalid env var values.
func TestApplyEnvVars_InvalidValues(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "invalid SFG_PORT",
			env:  map[string]string{"SFG_PORT": "not-an-int"},
		},
		{
			name: "invalid SFG_DISCOVER",
			env:  map[string]string{"SFG_DISCOVER": "not-a-bool"},
		},
		{
			name: "invalid SFG_DEBUG_DELAY_MS",
			env:  map[string]string{"SFG_DEBUG_DELAY_MS": "not-an-int"},
		},

		{
			name: "invalid SFG_HTTP_CACHE",
			env:  map[string]string{"SFG_HTTP_CACHE": "not-a-bool"},
		},
		{
			name: "invalid SFG_CACHE_PRELOAD",
			env:  map[string]string{"SFG_CACHE_PRELOAD": "not-a-bool"},
		},
		{
			name: "invalid SEPG_SESSION_SECURE",
			env:  map[string]string{"SEPG_SESSION_SECURE": "not-a-bool"},
		},
		{
			name: "invalid SEPG_SESSION_HTTPONLY",
			env:  map[string]string{"SEPG_SESSION_HTTPONLY": "not-a-bool"},
		},
		{
			name: "invalid SEPG_SESSION_MAX_AGE",
			env:  map[string]string{"SEPG_SESSION_MAX_AGE": "not-an-int"},
		},
		{
			name: "invalid SFG_RESTORE_LAST_KNOWN_GOOD",
			env:  map[string]string{"SFG_RESTORE_LAST_KNOWN_GOOD": "not-a-bool"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetEnv()
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			oldExit := getUsageExit()
			defer setUsageExit(oldExit)

			var exitMsg string
			setUsageExit(func(msg string) {
				exitMsg = msg
				panic(msg)
			})

			defer func() {
				if r := recover(); r == nil {
					t.Fatal("expected usageExit panic for invalid env var")
				}
				for k := range tt.env {
					if !strings.Contains(exitMsg, k) {
						t.Errorf("expected usageExit message to contain env var %q, got %q", k, exitMsg)
					}
				}
				if !strings.Contains(exitMsg, "invalid") {
					t.Errorf("expected usageExit message to contain 'invalid', got %q", exitMsg)
				}
			}()

			opt := defaultOpt()
			applyEnvVars(&opt)
		})
	}
}

// TestApplyEnvVars_RestoreLastKnownGood verifies the restore-last-known-good env var is parsed.
func TestApplyEnvVars_RestoreLastKnownGood(t *testing.T) {
	resetEnv()
	t.Setenv("SFG_RESTORE_LAST_KNOWN_GOOD", "true")

	opt := defaultOpt()
	applyEnvVars(&opt)

	if !opt.RestoreLastKnownGood.IsSet {
		t.Error("expected RestoreLastKnownGood.IsSet=true")
	}
	if !opt.RestoreLastKnownGood.Bool {
		t.Errorf("expected RestoreLastKnownGood.Bool=true, got %v", opt.RestoreLastKnownGood.Bool)
	}
}

// TestParse_Setting checks each setting read from its environment variable or
// flag: its value, and whether it is marked as set.
func TestParse_Setting(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		args    []string
		get     func(Opt) (value any, isSet bool)
		want    any
		wantSet bool
	}{
		{"http-cache unset", nil, nil, func(o Opt) (any, bool) { return o.EnableHTTPCache.Bool, o.EnableHTTPCache.IsSet }, false, false},
		{"http-cache env", map[string]string{"SFG_HTTP_CACHE": "false"}, nil, func(o Opt) (any, bool) { return o.EnableHTTPCache.Bool, o.EnableHTTPCache.IsSet }, false, true},
		{"http-cache flag", nil, []string{"-http-cache=false"}, func(o Opt) (any, bool) { return o.EnableHTTPCache.Bool, o.EnableHTTPCache.IsSet }, false, true},
		{"cache-preload env", map[string]string{"SFG_CACHE_PRELOAD": "false"}, nil, func(o Opt) (any, bool) { return o.EnableCachePreload.Bool, o.EnableCachePreload.IsSet }, false, true},
		{"cache-preload flag", nil, []string{"-cache-preload=true"}, func(o Opt) (any, bool) { return o.EnableCachePreload.Bool, o.EnableCachePreload.IsSet }, true, true},
		{"cache-batch-load flag", nil, []string{"-cache-batch-load"}, func(o Opt) (any, bool) { return o.CacheBatchLoad.Bool, o.CacheBatchLoad.IsSet }, true, true},
		{"log-level env", map[string]string{"SFG_LOG_LEVEL": "error"}, nil, func(o Opt) (any, bool) { return o.LogLevel.String, o.LogLevel.IsSet }, "error", true},
		{"log-level flag", nil, []string{"-log-level=warn"}, func(o Opt) (any, bool) { return o.LogLevel.String, o.LogLevel.IsSet }, "warn", true},
		{"log-level flag overrides env", map[string]string{"SFG_LOG_LEVEL": "debug"}, []string{"-log-level=info"}, func(o Opt) (any, bool) { return o.LogLevel.String, o.LogLevel.IsSet }, "info", true},
		{"unlock-account unset", nil, nil, func(o Opt) (any, bool) { return o.UnlockAccount.String, o.UnlockAccount.IsSet }, "", false},
		{"unlock-account flag", nil, []string{"-unlock-account=testuser"}, func(o Opt) (any, bool) { return o.UnlockAccount.String, o.UnlockAccount.IsSet }, "testuser", true},
		{"session secret env", map[string]string{"SEPG_SESSION_SECRET": "my-secret-key-with-at-least-32-bytes-long!"}, nil, func(o Opt) (any, bool) { return o.SessionSecret.String, o.SessionSecret.IsSet }, "my-secret-key-with-at-least-32-bytes-long!", true},
		{"session secure env", map[string]string{"SEPG_SESSION_SECURE": "false"}, nil, func(o Opt) (any, bool) { return o.SessionSecure.Bool, o.SessionSecure.IsSet }, false, true},
		{"session httponly env", map[string]string{"SEPG_SESSION_HTTPONLY": "false"}, nil, func(o Opt) (any, bool) { return o.SessionHttpOnly.Bool, o.SessionHttpOnly.IsSet }, false, true},
		{"session max age env", map[string]string{"SEPG_SESSION_MAX_AGE": "3600"}, nil, func(o Opt) (any, bool) { return o.SessionMaxAge.Int, o.SessionMaxAge.IsSet }, 3600, true},
		{"session samesite env", map[string]string{"SEPG_SESSION_SAMESITE": "Strict"}, nil, func(o Opt) (any, bool) { return o.SessionSameSite.String, o.SessionSameSite.IsSet }, "Strict", true},
		{"login rate limit env", map[string]string{"SEPG_LOGIN_RATE_LIMIT_PER_IP": "5"}, nil, func(o Opt) (any, bool) { return o.LoginRateLimitPerIP.Int, o.LoginRateLimitPerIP.IsSet }, 5, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetEnv()
			t.Setenv("SEPG_SESSION_SECRET", validTestSecret)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			os.Args = append([]string{"cmd"}, tt.args...)
			t.Cleanup(resetFlags)

			got, gotSet := tt.get(Parse())
			if got != tt.want || gotSet != tt.wantSet {
				t.Errorf("value, set = %v, %v; want %v, %v", got, gotSet, tt.want, tt.wantSet)
			}
		})
	}
}
