//go:build unix

package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "build", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	var wantVer string
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ARG PROTOBUF_VERSION="); ok {
			wantVer = v
			break
		}
	}
	if wantVer == "" {
		t.Fatal("ARG PROTOBUF_VERSION not found in build/Dockerfile")
	}

	code, stdout, stderr := runCLI(nil, "--version")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if got, want := strings.TrimSpace(stdout), "libprotoc "+wantVer; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNotices(t *testing.T) {
	dir := filepath.Join("..", "..", "third_party")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatalf("no entries in %s", dir)
	}

	code, stdout, stderr := runCLI(nil, "--notices")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	for _, e := range entries {
		body, err := os.ReadFile(filepath.Join(dir, e.Name(), "LICENSE"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout, string(body)) {
			t.Errorf("--notices missing full %s LICENSE", e.Name())
		}
	}
}

func TestPaths(t *testing.T) {
	t.Run("relative paths, UTF-8 cwd, argfile, and embedded WKT", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "café dir")
		writeFiles(t, root, map[string]string{
			"protos/a.proto": `edition = "2024";
package p;
import "google/protobuf/timestamp.proto";
import option "google/protobuf/go_features.proto";
option features.(pb.go).api_level = API_HYBRID;
message Event { google.protobuf.Timestamp when = 1; }
`,
			"work/args.rsp": strings.Join([]string{
				"-I", "../protos",
				"--include_imports",
				"--include_source_info",
				"--descriptor_set_out=../out/a.fds",
				"--dependency_out=../out/a.d",
				"a.proto",
			}, "\n") + "\n",
		})
		if err := os.MkdirAll(filepath.Join(root, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(filepath.Join(root, "work"))

		if code, _, stderr := runCLI(nil, "@args.rsp"); code != 0 {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
		if fi, err := os.Stat(filepath.Join(root, "out", "a.fds")); err != nil || fi.Size() == 0 {
			t.Fatalf("missing or empty descriptor set: %v", err)
		}
		dep, err := os.ReadFile(filepath.Join(root, "out", "a.d"))
		if err != nil || !strings.Contains(string(dep), "a.proto") || !strings.Contains(string(dep), "google/protobuf/timestamp.proto") {
			t.Fatalf("unexpected depfile: %q err=%v", dep, err)
		}
	})

	t.Run("user include shadows embedded WKT", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"shadow/google/protobuf/empty.proto": `syntax = "proto3";
package google.protobuf;
message Empty { string custom_shadow = 1; }
`,
			"use_empty.proto": `syntax = "proto3";
package p;
import "google/protobuf/empty.proto";
message U { google.protobuf.Empty e = 1; }
`,
		})
		t.Chdir(dir)

		in := strings.NewReader("e { custom_shadow: \"ok\" }\n")
		code, stdout, stderr := runCLI(in, "-I", "shadow", "-I", ".", "--encode=p.U", "use_empty.proto")
		if code != 0 || stdout == "" {
			t.Fatalf("code=%d len(stdout)=%d stderr=%s", code, len(stdout), stderr)
		}
	})

	t.Run("symlinked parent directory", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"real/shared.proto": "syntax = \"proto3\";\npackage p;\nmessage S {}\n",
			"real/sub/a.proto":  "syntax = \"proto3\";\npackage p;\nimport \"shared.proto\";\nmessage A { S s = 1; }\n",
		})
		if err := os.Symlink(filepath.Join(dir, "real", "sub"), filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)

		if code, _, stderr := runCLI(nil, "-I", "link", "-I", "link/..", "--descriptor_set_out=a.fds", "link/a.proto"); code != 0 {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
	})
}

func TestEncodeDecode(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"m.proto": "syntax = \"proto3\";\npackage p;\nmessage M { string name = 1; int32 n = 2; }\n",
	})
	t.Chdir(dir)

	code, wire, stderr := runCLI(strings.NewReader("name: \"hello\"\nn: 42\n"), "--encode=p.M", "m.proto")
	if code != 0 {
		t.Fatalf("encode: code=%d stderr=%s", code, stderr)
	}
	code, text, stderr := runCLI(strings.NewReader(wire), "--decode=p.M", "m.proto")
	if code != 0 || !strings.Contains(text, `name: "hello"`) || !strings.Contains(text, "n: 42") {
		t.Fatalf("decode: code=%d out=%q stderr=%s", code, text, stderr)
	}
	code, raw, stderr := runCLI(strings.NewReader(wire), "--decode_raw")
	if code != 0 || !strings.Contains(raw, `1: "hello"`) {
		t.Fatalf("decode_raw: code=%d out=%q stderr=%s", code, raw, stderr)
	}
}

func TestGuestStack(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"r.proto": "syntax = \"proto3\";\npackage p;\nmessage M { M m = 1; }\n",
	})
	t.Chdir(dir)
	nested := func(depth int) io.Reader {
		return strings.NewReader(strings.Repeat("m { ", depth) + strings.Repeat("}", depth))
	}

	// 2,000 levels fit inside the 8 MiB guest stack.
	if code, stdout, stderr := runCLI(nested(2000), "--encode=p.M", "r.proto"); code != 0 || stdout == "" {
		t.Fatalf("depth 2000: code=%d len(stdout)=%d stderr=%s", code, len(stdout), stderr)
	}
	// Overflowing the stack prints a single-line error and exits 134 instead of panicking.
	code, _, stderr := runCLI(nested(20000), "--encode=p.M", "r.proto")
	if code != trapExitCode || !strings.Contains(stderr, "guest trap:") || strings.Count(stderr, "\n") != 1 {
		t.Fatalf("depth 20000: code=%d stderr=%q, want %d and single-line guest trap", code, stderr, trapExitCode)
	}
}

func TestPluginBridge(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.proto": "syntax = \"proto3\";\npackage p;\nmessage M { string s = 1; }\n",
	})
	t.Chdir(dir)

	cases := []struct {
		name      string
		args      []string
		resp      []byte
		pluginErr error
		pluginLog string
		wantCall  pluginCall
		wantCode  int
		wantErr   []string
	}{
		{
			name:     "default PATH plugin",
			args:     []string{"--ok_out=.", "a.proto"},
			wantCall: pluginCall{program: "protoc-gen-ok", searchPath: true},
		},
		{
			name:     "prefix splits wrapper args",
			args:     []string{"--foo_prefix", "go tool", "--foo_out=.", "a.proto"},
			wantCall: pluginCall{program: "go", args: []string{"tool", "protoc-gen-foo"}, searchPath: true},
		},
		{
			name:     "prefix with explicit plugin",
			args:     []string{"--foo_prefix=go run", "--plugin=protoc-gen-foo=example.com/cmd/p", "--foo_out=.", "a.proto"},
			wantCall: pluginCall{program: "go", args: []string{"run", "example.com/cmd/p"}, searchPath: true},
		},
		{
			name:     "explicit plugin uses exact name",
			args:     []string{"--plugin=protoc-gen-x=local-plugin", "--x_out=.", "a.proto"},
			wantCall: pluginCall{program: "local-plugin"},
		},
		{
			name:     "codegen trace flag forwarded",
			args:     []string{"--enable_codegen_trace=", "--ok_out=.", "a.proto"},
			wantCall: pluginCall{program: "protoc-gen-ok", searchPath: true, codegenTrace: true},
		},
		{
			name:      "plugin error and stderr",
			args:      []string{"--ok_out=.", "a.proto"},
			pluginErr: errors.New("boom"),
			pluginLog: "plugin detail\n",
			wantCall:  pluginCall{program: "protoc-gen-ok", searchPath: true},
			wantCode:  1,
			wantErr:   []string{"plugin detail", "boom"},
		},
		{
			name:     "unparseable response",
			args:     []string{"--ok_out=.", "a.proto"},
			resp:     []byte{0xff, 0xff, 0xff, 0xff},
			wantCall: pluginCall{program: "protoc-gen-ok", searchPath: true},
			wantCode: 1,
			wantErr:  []string{"unparseable"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			var got pluginCall
			fake := func(call pluginCall, stderr io.Writer) ([]byte, error) {
				calls++
				if len(call.input) == 0 {
					t.Error("plugin received empty request")
				}
				got = call
				got.input = nil
				if len(got.args) == 0 {
					got.args = nil
				}
				_, _ = io.WriteString(stderr, tc.pluginLog)
				return tc.resp, tc.pluginErr
			}

			var errBuf bytes.Buffer
			if code := run(tc.args, nil, io.Discard, &errBuf, fake); code != tc.wantCode {
				t.Fatalf("code=%d, want %d (stderr=%s)", code, tc.wantCode, errBuf.String())
			}
			if calls != 1 {
				t.Fatalf("plugin called %d times, want 1", calls)
			}
			if !reflect.DeepEqual(got, tc.wantCall) {
				t.Errorf("call = %+v, want %+v", got, tc.wantCall)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(errBuf.String(), want) {
					t.Errorf("stderr = %q, want substring %q", errBuf.String(), want)
				}
			}
		})
	}
}

func TestExecPlugin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work dir")
	binDir := filepath.Join(t.TempDir(), "bin dir")
	linkHelper(t, binDir, "plugin")
	linkHelper(t, filepath.Join(dir, "relbin"), "rel-plugin")
	localPath := linkHelper(t, dir, "local-plugin")

	t.Setenv(codegenTraceEnv, "")
	if err := os.Unsetenv(codegenTraceEnv); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	cases := []struct {
		name       string
		call       pluginCall
		mode       string // defaults to "report"
		path       string // defaults to binDir
		traceEnv   string
		wantReport *helperReport
		wantErr    string
		wantErrIs  error
		wantStderr string
	}{
		{
			name:       "PATH lookup preserves argv0 and stdin",
			call:       pluginCall{program: "plugin", args: []string{"a", "b"}, searchPath: true, input: []byte("req")},
			wantReport: &helperReport{Args: []string{"plugin", "a", "b"}, Stdin: "req"},
		},
		{
			name:       "exact bare name resolves in cwd",
			call:       pluginCall{program: "local-plugin"},
			wantReport: &helperReport{Args: []string{"local-plugin"}},
		},
		{
			name:       "exact bare name skips PATH",
			call:       pluginCall{program: "plugin"},
			wantErr:    "Plugin failed with status code 1.",
			wantStderr: "relative to the current working directory",
		},
		{
			name:       "exact empty name fails",
			call:       pluginCall{program: ""},
			wantErr:    "Plugin failed with status code 1.",
			wantStderr: "relative to the current working directory",
		},
		{
			name:       "exact absolute path with spaces",
			call:       pluginCall{program: localPath},
			wantReport: &helperReport{Args: []string{localPath}},
		},
		{
			name:       "missing plugin on PATH",
			call:       pluginCall{program: "missing", searchPath: true},
			wantErr:    "Plugin failed with status code 1.",
			wantStderr: "PATH system variable",
		},
		{
			name:      "relative PATH fails with ErrDot",
			call:      pluginCall{program: "rel-plugin", searchPath: true},
			path:      "relbin:" + binDir,
			wantErrIs: exec.ErrDot,
		},
		{
			name:       "codegen trace sets env when unset",
			call:       pluginCall{program: "plugin", searchPath: true, codegenTrace: true},
			wantReport: &helperReport{Args: []string{"plugin"}, Trace: "yes"},
		},
		{
			name:       "codegen trace keeps existing env",
			call:       pluginCall{program: "plugin", searchPath: true, codegenTrace: true},
			traceEnv:   "custom",
			wantReport: &helperReport{Args: []string{"plugin"}, Trace: "custom"},
		},
		{
			name: "non-zero exit without draining stdin",
			// Exceed the typical 64 KiB pipe buffer so early close hits a blocked write.
			call:       pluginCall{program: "plugin", searchPath: true, input: bytes.Repeat([]byte("x"), 128<<10)},
			mode:       "fail",
			wantErr:    "Plugin failed with status code 7.",
			wantStderr: "boom\n",
		},
		{
			name:    "killed by signal",
			call:    pluginCall{program: "plugin", searchPath: true},
			mode:    "sigkill",
			wantErr: "Plugin killed by signal 9.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GO_PROTOC_HELPER", cmp.Or(tc.mode, "report"))
			t.Setenv("PATH", cmp.Or(tc.path, binDir))
			if tc.traceEnv != "" {
				t.Setenv(codegenTraceEnv, tc.traceEnv)
			}

			var errBuf bytes.Buffer
			out, err := execPlugin(tc.call, &errBuf)
			switch {
			case tc.wantErrIs != nil:
				if !errors.Is(err, tc.wantErrIs) {
					t.Fatalf("err = %v, want %v", err, tc.wantErrIs)
				}
			case tc.wantErr != "":
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v (stderr=%q)", err, errBuf.String())
			}
			if tc.wantStderr != "" && !strings.Contains(errBuf.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want substring %q", errBuf.String(), tc.wantStderr)
			}
			if tc.wantReport != nil {
				var got helperReport
				if err := json.Unmarshal(out, &got); err != nil {
					t.Fatalf("decode helper output %q: %v", out, err)
				}
				if !reflect.DeepEqual(got, *tc.wantReport) {
					t.Errorf("report = %+v, want %+v", got, *tc.wantReport)
				}
			}
		})
	}
}

func runCLI(stdin io.Reader, args ...string) (code int, stdout, stderr string) {
	var out, errBuf bytes.Buffer
	code = run(args, stdin, &out, &errBuf, execPlugin)
	return code, out.String(), errBuf.String()
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func linkHelper(t *testing.T, dir, name string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, name)
	if err := os.Symlink(exe, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

type helperReport struct {
	Args  []string
	Trace string
	Stdin string
}

// TestMain lets TestExecPlugin re-exec the test binary as a fake plugin.
func TestMain(m *testing.M) {
	switch mode := os.Getenv("GO_PROTOC_HELPER"); mode {
	case "":
		os.Exit(m.Run())
	case "report":
		in, err := io.ReadAll(os.Stdin)
		if err == nil {
			err = json.NewEncoder(os.Stdout).Encode(helperReport{
				Args:  os.Args,
				Trace: os.Getenv(codegenTraceEnv),
				Stdin: string(in),
			})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	case "fail":
		// Exit without draining stdin to verify early pipe close.
		fmt.Fprintln(os.Stderr, "boom")
		os.Exit(7)
	case "sigkill":
		if p, err := os.FindProcess(os.Getpid()); err == nil {
			_ = p.Signal(os.Kill)
		}
		os.Exit(1)
	default:
		fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
		os.Exit(2)
	}
}
