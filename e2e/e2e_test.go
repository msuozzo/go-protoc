//go:build unix

package e2e_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

var (
	protocBin string
	genGoBin  string
)

const bigPayloadLen = 1<<20 + 123

func TestMain(m *testing.M) {
	if os.Getenv("GO_PROTOC_E2E_PLUGIN") == "1" {
		runE2EPlugin()
		return
	}
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	binDir, err := os.MkdirTemp("", "go-protoc-e2e-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(binDir)

	protocBin = filepath.Join(binDir, "protoc")
	genGoBin = filepath.Join(binDir, "protoc-gen-go")
	for _, b := range []struct{ out, pkg string }{
		{protocBin, "github.com/msuozzo/go-protoc/cmd/protoc"},
		{genGoBin, "google.golang.org/protobuf/cmd/protoc-gen-go"},
	} {
		if out, err := exec.Command("go", "build", "-o", b.out, b.pkg).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build %s: %v\n%s", b.pkg, err, out)
			return 1
		}
	}
	return m.Run()
}

// runE2EPlugin acts as a synthetic protoc plugin selected by --<lang>_out=mode:dir.
func runE2EPlugin() {
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var req pluginpb.CodeGeneratorRequest
	if err := proto.Unmarshal(raw, &req); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	feats := uint64(pluginpb.CodeGeneratorResponse_FEATURE_PROTO3_OPTIONAL |
		pluginpb.CodeGeneratorResponse_FEATURE_SUPPORTS_EDITIONS)
	minEd := int32(descriptorpb.Edition_EDITION_2023)
	maxEd := int32(descriptorpb.Edition_EDITION_2024)
	resp := &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: &feats,
		MinimumEdition:    &minEd,
		MaximumEdition:    &maxEd,
	}
	switch req.GetParameter() {
	case "retention":
		var sawStripped, sawSource bool
		for _, f := range req.GetProtoFile() {
			if f.GetName() == "e24.proto" {
				b, _ := proto.Marshal(f)
				sawStripped = !bytes.Contains(b, []byte("stripped at runtime"))
			}
		}
		for _, f := range req.GetSourceFileDescriptors() {
			if f.GetName() == "e24.proto" {
				b, _ := proto.Marshal(f)
				sawSource = bytes.Contains(b, []byte("stripped at runtime"))
			}
		}
		if !sawStripped || !sawSource {
			resp.Error = proto.String(fmt.Sprintf("RETENTION_SOURCE mismatch: stripped=%v source=%v", sawStripped, sawSource))
		}
	case "a":
		resp.File = []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("gen.txt"), Content: proto.String("head\n// @@protoc_insertion_point(mid)\ntail\n")},
			{Name: proto.String("big.txt"), Content: proto.String(strings.Repeat("x", bigPayloadLen))},
		}
	case "b":
		resp.File = []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("gen.txt"), InsertionPoint: proto.String("mid"), Content: proto.String("inserted\n")},
		}
	case "err":
		resp.Error = proto.String("custom plugin error")
	default:
		resp.Error = proto.String("unknown mode: " + req.GetParameter())
	}
	out, err := proto.Marshal(resp)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runProtoc(t *testing.T, dir string, env []string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(protocBin, args...)
	cmd.Dir = dir
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("exec protoc %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	return code, outBuf.String(), errBuf.String()
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sampleProtos() map[string]string {
	return map[string]string{
		"p2.proto": `syntax = "proto2";
package sample;
option go_package = "example.com/sample";
message Legacy {
  required string id = 1;
  optional int32 count = 2 [default = 5];
}
`,
		"p3.proto": `syntax = "proto3";
package sample;
option go_package = "example.com/sample";
import "google/protobuf/timestamp.proto";
message Modern {
  optional string label = 1;
  google.protobuf.Timestamp created = 2;
  map<string, int64> counts = 3;
}
`,
		"e23.proto": `edition = "2023";
package sample;
option go_package = "example.com/sample";
message Ed2023 {
  string name = 1 [features.field_presence = IMPLICIT];
}
`,
		"opts.proto": `edition = "2024";
package sample;
option go_package = "example.com/sample";
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string source_only_note = 50001 [retention = RETENTION_SOURCE];
}
`,
		"e24.proto": `// Sample license header.

edition = "2024";
package sample;
option go_package = "example.com/sample";
import "google/protobuf/timestamp.proto";
import option "google/protobuf/go_features.proto";
import option "opts.proto";
option features.(pb.go).api_level = API_HYBRID;
export message Ed2024 {
  option (source_only_note) = "stripped at runtime";
  string good_name = 1;
  google.protobuf.Timestamp when = 2;
}
local message InternalOnly {
  int32 code = 1;
}
`,
	}
}

func TestGoGenerateWithGoTool(t *testing.T) {
	// Run inside a temporary subdirectory of the e2e module so go tool picks up
	// e2e/go.mod without needing network access or mutating tracked files.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// Prefix with "_" so Go's ./... pattern skips it if a run is killed early.
	pkgDir, err := os.MkdirTemp(wd, "_tmpgen-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pkgDir) })

	for name, body := range sampleProtos() {
		writeFile(t, filepath.Join(pkgDir, name), body)
	}
	writeFile(t, filepath.Join(pkgDir, "generate.go"), `package sample

//go:generate go tool protoc --go_prefix "go tool" --go_out=. --go_opt=paths=source_relative p2.proto p3.proto e23.proto opts.proto e24.proto
`)

	// Put a failing protoc-gen-go on PATH to prove --go_prefix "go tool" uses
	// the module's pinned tool directive instead of a global binary.
	poisonDir := t.TempDir()
	p := filepath.Join(poisonDir, "protoc-gen-go")
	writeFile(t, p, "#!/bin/sh\necho POISONED >&2\nexit 99\n")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", poisonDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	relPkg := "./" + filepath.Base(pkgDir)
	gen := exec.Command("go", "generate", relPkg)
	gen.Dir = wd
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("go generate failed: %v\n%s", err, out)
	}

	// Verify generated Go files compile cleanly.
	build := exec.Command("go", "build", relPkg)
	build.Dir = wd
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build generated package failed: %v\n%s", err, out)
	}

	// Also verify --go_prefix "go run" with an explicit package path.
	runOut := t.TempDir()
	goRun := exec.Command("go", "tool", "protoc",
		"--go_prefix", "go run",
		"--plugin=protoc-gen-go=google.golang.org/protobuf/cmd/protoc-gen-go",
		"--go_out="+runOut, "--go_opt=paths=source_relative",
		"e24.proto",
	)
	goRun.Dir = pkgDir
	if out, err := goRun.CombinedOutput(); err != nil {
		t.Fatalf("go run prefix failed: %v\n%s", err, out)
	}
	a, err := os.ReadFile(filepath.Join(pkgDir, "e24.pb.go"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(runOut, "e24.pb.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("go tool and go run outputs differ")
	}
}

func TestZipInsertionLargeAndRetention(t *testing.T) {
	dir := t.TempDir()
	for name, body := range sampleProtos() {
		writeFile(t, filepath.Join(dir, name), body)
	}
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pluginEnv := append(os.Environ(), "GO_PROTOC_E2E_PLUGIN=1")

	// protoc-gen-go with paths=import (nested dirs), .zip output, and RETENTION_SOURCE.
	importOut := filepath.Join(dir, "import_out")
	if err := os.MkdirAll(importOut, 0o755); err != nil {
		t.Fatal(err)
	}
	zipOut := filepath.Join(dir, "out.zip")
	code, _, stderr := runProtoc(t, dir, pluginEnv,
		"--plugin=protoc-gen-go="+genGoBin,
		"--plugin=protoc-gen-check="+testExe,
		"--go_out="+importOut,
		"--go_out=paths=source_relative:"+zipOut,
		"--check_out=retention:"+importOut,
		"e24.proto",
	)
	if code != 0 {
		t.Fatalf("zip/retention run: code=%d stderr=%s", code, stderr)
	}
	nestedDir := filepath.Join(importOut, "example.com", "sample")
	nestedEntries, err := os.ReadDir(nestedDir)
	if err != nil {
		t.Fatalf("missing nested output dir: %v", err)
	}
	zr, err := zip.OpenReader(zipOut)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	if len(zr.File) != len(nestedEntries) || len(zr.File) == 0 {
		var names []string
		for _, f := range zr.File {
			names = append(names, f.Name)
		}
		t.Fatalf("unexpected zip entries: %v (want %d files)", names, len(nestedEntries))
	}
	for _, zf := range zr.File {
		want, err := os.ReadFile(filepath.Join(nestedDir, zf.Name))
		if err != nil {
			t.Fatalf("missing nested output %s: %v", zf.Name, err)
		}
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		zipped, err := io.ReadAll(rc)
		rc.Close()
		if err != nil || !bytes.Equal(want, zipped) {
			t.Fatalf("zipped %s mismatch (err=%v)", zf.Name, err)
		}
	}

	// Insertion point, >1 MiB response, and CodeGeneratorResponse.error.
	outDir := filepath.Join(dir, "custom")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runProtoc(t, dir, pluginEnv,
		"--plugin=protoc-gen-a="+testExe,
		"--plugin=protoc-gen-b="+testExe,
		"--a_out=a:"+outDir,
		"--b_out=b:"+outDir,
		"p3.proto",
	)
	if code != 0 {
		t.Fatalf("insertion/large: code=%d stderr=%s", code, stderr)
	}
	gotGen, err := os.ReadFile(filepath.Join(outDir, "gen.txt"))
	if err != nil || !strings.Contains(string(gotGen), "head\ninserted\n// @@protoc_insertion_point(mid)\ntail\n") {
		t.Fatalf("unexpected insertion output: %q err=%v", gotGen, err)
	}
	gotBig, err := os.ReadFile(filepath.Join(outDir, "big.txt"))
	if err != nil || string(gotBig) != strings.Repeat("x", bigPayloadLen) {
		t.Fatalf("big.txt size=%d want=%d err=%v", len(gotBig), bigPayloadLen, err)
	}

	code, _, stderr = runProtoc(t, dir, pluginEnv,
		"--plugin=protoc-gen-err="+testExe,
		"--err_out=err:"+outDir,
		"p3.proto",
	)
	if code == 0 || !strings.Contains(stderr, "custom plugin error") {
		t.Fatalf("response error: code=%d stderr=%s", code, stderr)
	}
}

func TestParityWithNativeProtoc(t *testing.T) {
	native := os.Getenv("NATIVE_PROTOC")
	if native == "" {
		t.Skip("set NATIVE_PROTOC to compare against a matching native protoc binary")
	}
	code, wantVer, stderr := runProtoc(t, "", nil, "--version")
	if code != 0 {
		t.Fatalf("go-protoc --version: code=%d stderr=%s", code, stderr)
	}
	verOut, err := exec.Command(native, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("native --version: %v\n%s", err, verOut)
	}
	if got, want := strings.TrimSpace(string(verOut)), strings.TrimSpace(wantVer); got != want {
		t.Fatalf("native version %q != %q", got, want)
	}

	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	for name, body := range sampleProtos() {
		writeFile(t, filepath.Join(srcDir, name), body)
	}
	natOut := filepath.Join(dir, "native")
	goOut := filepath.Join(dir, "go")
	for _, d := range []string{natOut, goOut} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	files := []string{"p2.proto", "p3.proto", "e23.proto", "opts.proto", "e24.proto"}
	natArgs := append([]string{
		"-I", srcDir,
		"--plugin=protoc-gen-go=" + genGoBin,
		"--go_out=" + natOut, "--go_opt=paths=source_relative",
		"--descriptor_set_out=" + filepath.Join(natOut, "all.fds"),
		"--include_imports", "--include_source_info",
	}, files...)
	if out, err := exec.Command(native, natArgs...).CombinedOutput(); err != nil {
		t.Fatalf("native protoc failed: %v\n%s", err, out)
	}

	goArgs := append([]string{
		"-I", srcDir,
		"--plugin=protoc-gen-go=" + genGoBin,
		"--go_out=" + goOut, "--go_opt=paths=source_relative",
		"--descriptor_set_out=" + filepath.Join(goOut, "all.fds"),
		"--include_imports", "--include_source_info",
	}, files...)
	code, _, stderr = runProtoc(t, dir, nil, goArgs...)
	if code != 0 {
		t.Fatalf("go-protoc failed: code=%d stderr=%s", code, stderr)
	}

	natEntries, err := os.ReadDir(natOut)
	if err != nil {
		t.Fatal(err)
	}
	goEntries, err := os.ReadDir(goOut)
	if err != nil {
		t.Fatal(err)
	}
	if len(natEntries) != len(goEntries) {
		t.Fatalf("output file count mismatch: got %d, want %d", len(goEntries), len(natEntries))
	}
	for _, ent := range natEntries {
		f := ent.Name()
		want, err := os.ReadFile(filepath.Join(natOut, f))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(goOut, f))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			if f == "all.fds" {
				var wf, gf descriptorpb.FileDescriptorSet
				_ = proto.Unmarshal(want, &wf)
				_ = proto.Unmarshal(got, &gf)
				t.Fatalf("all.fds differs: proto.Equal=%v len(got)=%d len(want)=%d", proto.Equal(&wf, &gf), len(got), len(want))
			}
			t.Fatalf("%s differs from native protoc (got %d B, want %d B)", f, len(got), len(want))
		}
	}
}
