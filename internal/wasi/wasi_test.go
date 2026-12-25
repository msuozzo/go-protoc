//go:build unix

package wasi

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

type testMem struct{ buf []byte }

func (m *testMem) Slice() *[]byte { return &m.buf }

func newTestHost(t *testing.T, opts Options) (*Host, *testMem) {
	t.Helper()
	h := New(opts)
	m := &testMem{buf: make([]byte, 4096)}
	h.Init(m)
	t.Cleanup(func() { _ = h.Close() })
	return h, m
}

func putStr(m *testMem, off int32, s string) (int32, int32) {
	copy(m.buf[off:], s)
	return off, int32(len(s))
}

func TestWKTReadOnlyAndTraversal(t *testing.T) {
	wkt := fstest.MapFS{
		"google/protobuf/empty.proto": {Data: []byte("syntax = \"proto3\";\n")},
	}
	h, m := newTestHost(t, Options{WKT: wkt})

	p, n := putStr(m, 0, "google/protobuf/empty.proto")
	// O_WRONLY after wasi-libc masks out write rights leaves both read and write clear.
	if got := h.Xpath_open(wktFD, lookupSymlinkFollow, p, n, 0, 0, 0, 0, 1024); got != errnoRofs {
		t.Fatalf("masked O_WRONLY: got %d, want EROFS (%d)", got, errnoRofs)
	}
	if got := h.Xpath_open(wktFD, lookupSymlinkFollow, p, n, oflagsCreat, rightFdRead|rightFdWrite, 0, 0, 1024); got != errnoRofs {
		t.Fatalf("O_CREAT: got %d, want EROFS (%d)", got, errnoRofs)
	}
	if got := h.Xpath_create_directory(wktFD, p, n); got != errnoRofs {
		t.Fatalf("mkdir: got %d, want EROFS (%d)", got, errnoRofs)
	}

	// Traversal outside wktMount is rejected.
	tp, tn := putStr(m, 128, "../etc/passwd")
	if got := h.Xpath_filestat_get(wktFD, lookupSymlinkFollow, tp, tn, 1024); got != errnoNotcapable {
		t.Fatalf("traversal: got %d, want ENOTCAPABLE (%d)", got, errnoNotcapable)
	}

	// Opening the virtual root directory itself succeeds and stats as a directory.
	rp, rn := putStr(m, 200, ".")
	if got := h.Xpath_open(wktFD, lookupSymlinkFollow, rp, rn, oflagsDirectory, rightFdRead, 0, 0, 1024); got != errnoSuccess {
		t.Fatalf("open wkt root: got %d", got)
	}
	rootOpenFD := int32(binary.LittleEndian.Uint32(m.buf[1024:]))
	if got := h.Xfd_filestat_get(rootOpenFD, 1100); got != errnoSuccess || m.buf[1100+16] != filetypeDirectory {
		t.Fatalf("stat wkt root: errno=%d type=%d", got, m.buf[1100+16])
	}
	// iovec at 256 -> buf 300, len 16.
	binary.LittleEndian.PutUint32(m.buf[256:260], 300)
	binary.LittleEndian.PutUint32(m.buf[260:264], 16)
	if got := h.Xfd_read(rootOpenFD, 256, 1, 1028); got != errnoIsdir {
		t.Fatalf("read wkt root: got %d, want EISDIR (%d)", got, errnoIsdir)
	}
	if got := h.Xfd_seek(rootOpenFD, 0, io.SeekStart, 1032); got != errnoIsdir {
		t.Fatalf("seek wkt root: got %d, want EISDIR (%d)", got, errnoIsdir)
	}

	// Opening and reading/seeking a WKT file succeeds.
	if got := h.Xpath_open(wktFD, lookupSymlinkFollow, p, n, 0, rightFdRead, 0, 0, 1024); got != errnoSuccess {
		t.Fatalf("open wkt file: got %d", got)
	}
	fd := int32(binary.LittleEndian.Uint32(m.buf[1024:]))
	if got := h.Xfd_fdstat_get(fd, 1100); got != errnoSuccess || binary.LittleEndian.Uint64(m.buf[1100+8:])&writeRights != 0 {
		t.Fatalf("fdstat wkt file: errno=%d rights=%#x", got, binary.LittleEndian.Uint64(m.buf[1100+8:]))
	}
	if got := h.Xfd_write(fd, 256, 1, 1028); got != errnoRofs {
		t.Fatalf("write wkt file: got %d, want EROFS (%d)", got, errnoRofs)
	}
	if got := h.Xfd_seek(fd, 0, 99, 1032); got != errnoInval {
		t.Fatalf("invalid whence: got %d, want EINVAL", got)
	}
	if got := h.Xfd_seek(fd, -1, io.SeekStart, 1032); got != errnoInval {
		t.Fatalf("negative seek: got %d, want EINVAL", got)
	}
	if got := h.Xfd_seek(fd, 0, 2, 1032); got != errnoSuccess {
		t.Fatalf("seek end: got %d", got)
	}
	if sz := binary.LittleEndian.Uint64(m.buf[1032:]); sz != uint64(len("syntax = \"proto3\";\n")) {
		t.Fatalf("seek size: got %d", sz)
	}
}

func TestProcSelfExe(t *testing.T) {
	h, m := newTestHost(t, Options{})

	p, n := putStr(m, 0, "proc/self/exe")
	if got := h.Xpath_readlink(rootFD, p, n, 256, 128, 512); got != errnoSuccess {
		t.Fatalf("readlink /proc/self/exe: got %d", got)
	}
	used := binary.LittleEndian.Uint32(m.buf[512:])
	if got := string(m.buf[256 : 256+used]); got != virtualExe {
		t.Fatalf("readlink got %q, want %q", got, virtualExe)
	}
	op, on := putStr(m, 0, "tmp/hello.txt")
	if got := h.Xpath_readlink(rootFD, op, on, 256, 128, 512); got != errnoInval {
		t.Fatalf("readlink non-self: got %d, want EINVAL", got)
	}
}

func TestNegativeFDAndBoundsOverflow(t *testing.T) {
	h, m := newTestHost(t, Options{})
	if got := h.Xfd_fdstat_get(-1, 0); got != errnoBadf {
		t.Fatalf("fdstat(-1): got %d, want EBADF", got)
	}
	if got := h.Xfd_close(0); got != errnoBadf {
		t.Fatalf("close(0): got %d, want EBADF", got)
	}
	if got := h.Xfd_seek(1, 0, 0, 0); got != errnoSpipe {
		t.Fatalf("seek(1): got %d, want ESPIPE", got)
	}

	// Embedded NUL in path returns EINVAL.
	p, n := putStr(m, 0, "a\x00b")
	if got := h.Xpath_filestat_get(rootFD, 0, p, n, 128); got != errnoInval {
		t.Fatalf("nul path: got %d, want EINVAL", got)
	}

	// uint32 wrap-around in ptr+len must panic rather than slice empty/low memory.
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on uint32 wrap-around")
		}
	}()
	_ = h.Xpath_filestat_get(rootFD, 0, -4, 8, 128)
}

func TestOpenNoFollow(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.txt")
	link := filepath.Join(dir, "link.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	h, m := newTestHost(t, Options{})
	p, n := putStr(m, 0, strings.TrimPrefix(link, "/"))
	if got := h.Xpath_open(rootFD, 0, p, n, 0, rightFdRead, 0, 0, 1024); got != errnoLoop {
		t.Fatalf("O_NOFOLLOW on symlink: got %d, want ELOOP (%d)", got, errnoLoop)
	}
	if got := h.Xpath_open(rootFD, lookupSymlinkFollow, p, n, 0, rightFdRead, 0, 0, 1024); got != errnoSuccess {
		t.Fatalf("follow symlink: got %d", got)
	}
}

type emptyThenReader struct {
	empties int
	data    []byte
}

func (r *emptyThenReader) Read(p []byte) (int, error) {
	if r.empties > 0 {
		r.empties--
		return 0, nil
	}
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, io.EOF
}

func TestFdReadEmptyRetryAndFdWrite(t *testing.T) {
	var stdout bytes.Buffer
	h, m := newTestHost(t, Options{
		Stdin:  &emptyThenReader{empties: 2, data: []byte("abc")},
		Stdout: &stdout,
	})
	// iovec at 0 -> buf 64, len 16.
	binary.LittleEndian.PutUint32(m.buf[0:4], 64)
	binary.LittleEndian.PutUint32(m.buf[4:8], 16)
	if got := h.Xfd_read(0, 0, 1, 128); got != errnoSuccess {
		t.Fatalf("fd_read after (0, nil): got %d", got)
	}
	if n := binary.LittleEndian.Uint32(m.buf[128:132]); n != 3 || string(m.buf[64:67]) != "abc" {
		t.Fatalf("fd_read got n=%d data=%q", n, m.buf[64:64+n])
	}
	// Subsequent read reports EOF as (0, errnoSuccess).
	if got := h.Xfd_read(0, 0, 1, 128); got != errnoSuccess || binary.LittleEndian.Uint32(m.buf[128:132]) != 0 {
		t.Fatalf("fd_read EOF: errno=%d n=%d", got, binary.LittleEndian.Uint32(m.buf[128:132]))
	}
	// A reader that never makes progress stops with EIO instead of looping.
	hStuck, mStuck := newTestHost(t, Options{
		Stdin: &emptyThenReader{empties: maxConsecutiveEmptyReads + 1},
	})
	binary.LittleEndian.PutUint32(mStuck.buf[0:4], 64)
	binary.LittleEndian.PutUint32(mStuck.buf[4:8], 16)
	if got := hStuck.Xfd_read(0, 0, 1, 128); got != errnoIO {
		t.Fatalf("stuck fd_read: got %d, want EIO (%d)", got, errnoIO)
	}
	// fd_write gathers across two iovecs.
	copy(m.buf[200:], "he")
	copy(m.buf[210:], "llo")
	binary.LittleEndian.PutUint32(m.buf[0:4], 200)
	binary.LittleEndian.PutUint32(m.buf[4:8], 2)
	binary.LittleEndian.PutUint32(m.buf[8:12], 210)
	binary.LittleEndian.PutUint32(m.buf[12:16], 3)
	if got := h.Xfd_write(1, 0, 2, 128); got != errnoSuccess || stdout.String() != "hello" {
		t.Fatalf("fd_write: errno=%d out=%q", got, stdout.String())
	}
}

func TestErrnoAndFilestatTimestamps(t *testing.T) {
	cases := []struct {
		err  error
		want int32
	}{
		{syscall.EBUSY, errnoBusy},
		{syscall.EDQUOT, errnoDquot},
		{syscall.EFBIG, errnoFbig},
		{syscall.EMLINK, errnoMlink},
		{syscall.ETXTBSY, errnoTxtbsy},
	}
	for _, tc := range cases {
		if got := toErrno(tc.err); got != tc.want {
			t.Errorf("toErrno(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}

	h, m := newTestHost(t, Options{})
	h.writeFilestat(0, filetypeRegular, 1, time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC))
	if got := binary.LittleEndian.Uint64(m.buf[48:56]); got != 0 {
		t.Errorf("pre-1970 mtim = %d, want 0", got)
	}
	h.writeFilestat(0, filetypeRegular, 1, time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC))
	if got := binary.LittleEndian.Uint64(m.buf[48:56]); got != 0 {
		t.Errorf("year-3000 mtim = %d, want 0", got)
	}
}
