//go:build unix

// Command protoc runs the Protocol Buffers compiler (protoc) in pure Go with
// no cgo and no external dependencies.
//
// Built-in language code generators are omitted. Every --<lang>_out flag
// invokes its protoc-gen-<lang> plugin as a subprocess, which can be paired
// with --<lang>_prefix (for example --go_prefix "go tool").
package main

//go:generate ../../build/regen.sh

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/msuozzo/go-protoc/internal/wasi"
	"github.com/msuozzo/go-protoc/internal/wasm"
)

const (
	pluginFlagExactName    = 1 << 0
	pluginFlagCodegenTrace = 1 << 1
	codegenTraceEnv        = "PROTOC_CODEGEN_TRACE"
	maxPluginPayload       = math.MaxInt32
	trapExitCode           = 134
)

//go:embed wkt
var embeddedWKT embed.FS

var wktFS, _ = fs.Sub(embeddedWKT, "wkt")

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, execPlugin))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, runPlugin pluginFunc) int {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "protoc: %v\n", err)
		return 1
	}

	wh := wasi.New(wasi.Options{
		Args: append([]string{"protoc"}, args...),
		// TZ=UTC avoids absl::InitializeLog opening /etc/localtime on every run.
		Env:    []string{"PWD=" + dir, "TZ=UTC"},
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
		WKT:    wktFS,
	})
	defer wh.Close()
	return runModule(&pluginHost{wh: wh, stderr: stderr, exec: runPlugin}, wh, stderr)
}

func runModule(ph *pluginHost, wh *wasi.Host, stderr io.Writer) (code int) {
	defer func() {
		if r := recover(); r != nil {
			if ee, ok := r.(*wasi.ExitError); ok {
				code = int(ee.Code)
				return
			}
			fmt.Fprintf(stderr, "protoc: guest trap: %v\n", r)
			code = trapExitCode
		}
	}()
	wasm.New(ph, wh).X_start()
	return 0
}

type pluginCall struct {
	program      string
	args         []string
	searchPath   bool
	codegenTrace bool
	input        []byte
}

type pluginFunc func(call pluginCall, stderr io.Writer) ([]byte, error)

type pluginHost struct {
	wh     *wasi.Host
	stderr io.Writer
	exec   pluginFunc
	staged []byte
}

func (p *pluginHost) stageError(msg string) int32 {
	p.staged = []byte(msg)
	return -int32(len(p.staged)) - 1
}

func (p *pluginHost) Xrun_plugin(argvPtr, argvLen, flags, reqPtr, reqLen int32) int32 {
	parts := strings.Split(string(p.wh.Slice(argvPtr, argvLen)), "\x00")
	// p.exec completes before returning to the guest, so linear memory
	// cannot grow while input is read.
	resp, err := p.exec(pluginCall{
		program:      parts[0],
		args:         parts[1:],
		searchPath:   flags&pluginFlagExactName == 0,
		codegenTrace: flags&pluginFlagCodegenTrace != 0,
		input:        p.wh.Slice(reqPtr, reqLen),
	}, p.stderr)
	if err != nil {
		return p.stageError(err.Error())
	}
	if len(resp) > maxPluginPayload {
		return p.stageError("Plugin response exceeds 2 GiB limit.")
	}
	p.staged = resp
	return int32(len(resp))
}

func (p *pluginHost) Xread_plugin_out(dst, n int32) {
	copy(p.wh.Slice(dst, n), p.staged[:uint32(n)])
	p.staged = nil
}

func reportMissingPlugin(stderr io.Writer, program string, searchPath bool) error {
	if searchPath {
		fmt.Fprintf(stderr, "%s: program not found or is not executable\n"+
			"Please specify a program using absolute path or make sure "+
			"the program is available in your PATH system variable\n", program)
	} else {
		fmt.Fprintf(stderr, "%s: program not found or is not executable\n"+
			"Please specify a program using an absolute path or a path "+
			"relative to the current working directory\n", program)
	}
	return errors.New("Plugin failed with status code 1.")
}

func execPlugin(call pluginCall, stderr io.Writer) ([]byte, error) {
	target := call.program
	if !call.searchPath && target != "" && !strings.ContainsRune(target, '/') {
		target = "./" + target
	}
	prog, err := exec.LookPath(target)
	if errors.Is(err, exec.ErrDot) {
		return nil, fmt.Errorf("found %q via relative PATH: %w (use an absolute PATH entry or --plugin)", prog, exec.ErrDot)
	}
	if err != nil {
		return nil, reportMissingPlugin(stderr, call.program, call.searchPath)
	}

	cmd := exec.Command(prog, call.args...)
	// Preserve the caller-visible argv[0].
	cmd.Args[0] = call.program
	if call.codegenTrace {
		if _, exists := os.LookupEnv(codegenTraceEnv); !exists {
			cmd.Env = append(os.Environ(), codegenTraceEnv+"=yes")
		}
	}
	var stdout bytes.Buffer
	cmd.Stdin = bytes.NewReader(call.input)
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if ws := exitErr.Sys().(syscall.WaitStatus); ws.Signaled() {
				return nil, fmt.Errorf("Plugin killed by signal %d.", int(ws.Signal()))
			}
			return nil, fmt.Errorf("Plugin failed with status code %d.", exitErr.ExitCode())
		}
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, exec.ErrNotFound) {
			return nil, reportMissingPlugin(stderr, call.program, call.searchPath)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}
