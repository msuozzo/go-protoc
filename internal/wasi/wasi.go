//go:build unix

// Package wasi implements the subset of WASI preview1 imported by protoc.
//
// It exposes two preopened directories:
//   - fd 3 ("/"): the host filesystem, read-write, with /proc/self/exe
//     synthesized as a symlink to /__protoc__/include/protoc so protoc
//     discovers the embedded well-known-type headers via its own default
//     include search.
//   - fd 4 ("/__protoc__/include"): a read-only virtual tree serving the
//     embedded well-known-type .proto files.
package wasi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Errno values from wasi/wasip1.h.
const (
	errnoSuccess     = 0
	errnoAcces       = 2
	errnoAgain       = 6
	errnoBadf        = 8
	errnoBusy        = 10
	errnoDquot       = 19
	errnoExist       = 20
	errnoFbig        = 22
	errnoInval       = 28
	errnoIO          = 29
	errnoIsdir       = 31
	errnoLoop        = 32
	errnoMfile       = 33
	errnoMlink       = 34
	errnoNametoolong = 37
	errnoNfile       = 41
	errnoNoent       = 44
	errnoNospc       = 51
	errnoNosys       = 52
	errnoNotdir      = 54
	errnoNotempty    = 55
	errnoPerm        = 63
	errnoPipe        = 64
	errnoRofs        = 69
	errnoSpipe       = 70
	errnoTxtbsy      = 74
	errnoXdev        = 75
	errnoNotcapable  = 76
)

const (
	filetypeUnknown   = 0
	filetypeCharDev   = 2
	filetypeDirectory = 3
	filetypeRegular   = 4
	filetypeSymlink   = 7
)

const (
	oflagsCreat     = 1 << 0
	oflagsDirectory = 1 << 1
	oflagsExcl      = 1 << 2
	oflagsTrunc     = 1 << 3

	fdflagsAppend = 1 << 0
	fdflagsSync   = 1 << 4

	lookupSymlinkFollow = 1 << 0

	rightFdRead            = 1 << 1
	rightFdWrite           = 1 << 6
	rightFdAllocate        = 1 << 8
	rightFdFilestatSetSize = 1 << 22
	writeRights            = rightFdWrite | rightFdAllocate | rightFdFilestatSetSize

	rootFD                   = 3
	wktFD                    = 4
	wktMount                 = "/__protoc__/include"
	virtualExe               = "/__protoc__/include/protoc"
	procSelfExe              = "/proc/self/exe"
	firstOpenFD              = 5
	maxConsecutiveEmptyReads = 100
)

var monoEpoch = time.Now()

type memory interface {
	Slice() *[]byte
}

// ExitError is panicked when the guest invokes proc_exit.
type ExitError struct{ Code int32 }

func (e *ExitError) Error() string {
	return fmt.Sprintf("wasi: proc_exit(%d)", e.Code)
}

// Options configures a Host instance.
type Options struct {
	Args   []string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// WKT is rooted at the include directory containing google/protobuf/*.proto.
	WKT fs.FS
}

type fdEntry struct {
	virtual bool
	// name is the "/"-rooted guest path when !virtual, or a clean path under
	// wktMount when virtual.
	name string
	file fs.File
}

// Host implements the wasi_snapshot_preview1 interface for a single run. It is
// not safe for concurrent use across goroutines.
type Host struct {
	mem  memory
	opts Options
	fds  []*fdEntry
	free []int32
}

// New creates a Host with the given options.
func New(opts Options) *Host {
	if opts.Stdin == nil {
		opts.Stdin = bytes.NewReader(nil)
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	return &Host{
		opts: opts,
		fds:  make([]*fdEntry, firstOpenFD),
	}
}

// Init is called by wasm2go's New constructor to bind linear memory.
func (h *Host) Init(m any) {
	h.mem = m.(memory)
}

// Close closes any files the guest left open.
func (h *Host) Close() error {
	var first error
	for i := firstOpenFD; i < len(h.fds); i++ {
		if e := h.fds[i]; e != nil {
			if err := e.file.Close(); err != nil && first == nil {
				first = err
			}
			h.fds[i] = nil
		}
	}
	return first
}

// Slice returns a bounds-checked, capacity-capped view of guest linear memory.
func (h *Host) Slice(ptr, n int32) []byte {
	return h.sliceU(uint32(ptr), uint32(n))
}

func (h *Host) sliceU(ptr, n uint32) []byte {
	return h.slice64(uint64(ptr), uint64(n))
}

func (h *Host) slice64(start, n uint64) []byte {
	b := *h.mem.Slice()
	if start > uint64(len(b)) || n > uint64(len(b))-start {
		panic("wasi: linear memory access out of bounds")
	}
	end := start + n
	return b[start:end:end]
}

func (h *Host) str(ptr, n int32) string {
	return string(h.Slice(ptr, n))
}

func (h *Host) put32(ptr int32, v uint32) {
	binary.LittleEndian.PutUint32(h.sliceU(uint32(ptr), 4), v)
}

func (h *Host) put64(ptr int32, v uint64) {
	binary.LittleEndian.PutUint64(h.sliceU(uint32(ptr), 8), v)
}

var posixErrnos = map[syscall.Errno]int32{
	syscall.EACCES:       errnoAcces,
	syscall.EAGAIN:       errnoAgain,
	syscall.EBADF:        errnoBadf,
	syscall.EBUSY:        errnoBusy,
	syscall.EDQUOT:       errnoDquot,
	syscall.EEXIST:       errnoExist,
	syscall.EFBIG:        errnoFbig,
	syscall.EINVAL:       errnoInval,
	syscall.EISDIR:       errnoIsdir,
	syscall.ELOOP:        errnoLoop,
	syscall.EMFILE:       errnoMfile,
	syscall.EMLINK:       errnoMlink,
	syscall.ENAMETOOLONG: errnoNametoolong,
	syscall.ENFILE:       errnoNfile,
	syscall.ENOENT:       errnoNoent,
	syscall.ENOSPC:       errnoNospc,
	syscall.ENOSYS:       errnoNosys,
	syscall.ENOTDIR:      errnoNotdir,
	syscall.ENOTEMPTY:    errnoNotempty,
	syscall.EPERM:        errnoPerm,
	syscall.EPIPE:        errnoPipe,
	syscall.EROFS:        errnoRofs,
	syscall.ESPIPE:       errnoSpipe,
	syscall.ETXTBSY:      errnoTxtbsy,
	syscall.EXDEV:        errnoXdev,
}

func toErrno(err error) int32 {
	if err == nil {
		return errnoSuccess
	}
	var en syscall.Errno
	if errors.As(err, &en) {
		if code, ok := posixErrnos[en]; ok {
			return code
		}
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errnoNoent
	case errors.Is(err, fs.ErrExist):
		return errnoExist
	case errors.Is(err, fs.ErrPermission):
		return errnoAcces
	case errors.Is(err, fs.ErrInvalid):
		return errnoInval
	case errors.Is(err, fs.ErrClosed):
		return errnoBadf
	}
	return errnoIO
}

func filetype(mode fs.FileMode) byte {
	switch {
	case mode.IsRegular():
		return filetypeRegular
	case mode.IsDir():
		return filetypeDirectory
	case mode&fs.ModeSymlink != 0:
		return filetypeSymlink
	case mode&fs.ModeCharDevice != 0:
		return filetypeCharDev
	}
	return filetypeUnknown
}

func (h *Host) entry(fd int32) *fdEntry {
	if fd < firstOpenFD || int(fd) >= len(h.fds) {
		return nil
	}
	return h.fds[fd]
}

func (h *Host) alloc(e *fdEntry) int32 {
	if n := len(h.free); n > 0 {
		fd := h.free[n-1]
		h.free = h.free[:n-1]
		h.fds[fd] = e
		return fd
	}
	h.fds = append(h.fds, e)
	return int32(len(h.fds) - 1)
}

func (h *Host) writeStringListSizes(items []string, countPtr, sizePtr int32) int32 {
	var total uint64
	for _, s := range items {
		total += uint64(len(s)) + 1
	}
	if total > uint64(^uint32(0)) {
		return errnoInval
	}
	h.put32(countPtr, uint32(len(items)))
	h.put32(sizePtr, uint32(total))
	return errnoSuccess
}

func (h *Host) writeStringList(items []string, ptrs, buf int32) int32 {
	ptrTable := h.slice64(uint64(uint32(ptrs)), uint64(len(items))*4)
	off := uint32(buf)
	for i, s := range items {
		binary.LittleEndian.PutUint32(ptrTable[i*4:], off)
		n := uint32(len(s))
		dst := h.sliceU(off, n+1)
		copy(dst, s)
		dst[n] = 0
		off += n + 1
	}
	return errnoSuccess
}

func (h *Host) Xargs_sizes_get(argc, bufSize int32) int32 {
	return h.writeStringListSizes(h.opts.Args, argc, bufSize)
}

func (h *Host) Xargs_get(argv, buf int32) int32 {
	return h.writeStringList(h.opts.Args, argv, buf)
}

func (h *Host) Xenviron_sizes_get(count, bufSize int32) int32 {
	return h.writeStringListSizes(h.opts.Env, count, bufSize)
}

func (h *Host) Xenviron_get(environ, buf int32) int32 {
	return h.writeStringList(h.opts.Env, environ, buf)
}

func (h *Host) Xclock_time_get(id int32, _ int64, out int32) int32 {
	var ns int64
	switch id {
	case 0:
		ns = time.Now().UnixNano()
	case 1, 2, 3:
		ns = time.Since(monoEpoch).Nanoseconds()
	default:
		return errnoInval
	}
	h.put64(out, uint64(ns))
	return errnoSuccess
}

func (h *Host) Xpoll_oneoff(_, _, _, _ int32) int32 { return errnoNosys }
func (h *Host) Xsched_yield() int32                 { runtime.Gosched(); return errnoSuccess }
func (h *Host) Xproc_exit(code int32)               { panic(&ExitError{Code: code}) }

func preopenName(fd int32) (string, bool) {
	switch fd {
	case rootFD:
		return "/", true
	case wktFD:
		return wktMount, true
	}
	return "", false
}

func (h *Host) Xfd_prestat_get(fd, out int32) int32 {
	name, ok := preopenName(fd)
	if !ok {
		return errnoBadf
	}
	buf := h.sliceU(uint32(out), 8)
	binary.LittleEndian.PutUint32(buf[0:4], 0)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(name)))
	return errnoSuccess
}

func (h *Host) Xfd_prestat_dir_name(fd, dst, n int32) int32 {
	name, ok := preopenName(fd)
	if !ok {
		return errnoBadf
	}
	if uint32(n) < uint32(len(name)) {
		return errnoNametoolong
	}
	copy(h.Slice(dst, n), name)
	return errnoSuccess
}

func (h *Host) Xfd_fdstat_get(fd, out int32) int32 {
	var ft byte
	rights := ^uint64(0)
	switch {
	case fd >= 0 && fd <= 2:
		ft = filetypeCharDev
	case fd == rootFD:
		ft = filetypeDirectory
	case fd == wktFD:
		ft = filetypeDirectory
		rights &^= writeRights
	default:
		e := h.entry(fd)
		if e == nil {
			return errnoBadf
		}
		fi, err := e.file.Stat()
		if err != nil {
			return toErrno(err)
		}
		ft = filetype(fi.Mode())
		if _, ok := e.file.(io.Writer); !ok {
			rights &^= writeRights
		}
	}
	buf := h.sliceU(uint32(out), 24)
	clear(buf)
	buf[0] = ft
	binary.LittleEndian.PutUint64(buf[8:16], rights)
	binary.LittleEndian.PutUint64(buf[16:24], rights)
	return errnoSuccess
}

func (h *Host) Xfd_fdstat_set_flags(fd, _ int32) int32 {
	if fd < 0 || (fd >= firstOpenFD && h.entry(fd) == nil) {
		return errnoBadf
	}
	return errnoSuccess
}

func (h *Host) writeFilestat(out int32, ft byte, size uint64, modTime time.Time) {
	buf := h.sliceU(uint32(out), 64)
	clear(buf)
	var mtim uint64
	if !modTime.IsZero() {
		if sec := modTime.Unix(); sec >= 0 && uint64(sec) <= math.MaxUint64/1_000_000_000-1 {
			mtim = uint64(sec)*1_000_000_000 + uint64(modTime.Nanosecond())
		}
	}
	buf[16] = ft
	binary.LittleEndian.PutUint64(buf[24:32], 1)
	binary.LittleEndian.PutUint64(buf[32:40], size)
	binary.LittleEndian.PutUint64(buf[40:48], mtim)
	binary.LittleEndian.PutUint64(buf[48:56], mtim)
	binary.LittleEndian.PutUint64(buf[56:64], mtim)
}

func (h *Host) Xfd_filestat_get(fd, out int32) int32 {
	switch {
	case fd >= 0 && fd <= 2:
		h.writeFilestat(out, filetypeCharDev, 0, time.Time{})
		return errnoSuccess
	case fd == rootFD || fd == wktFD:
		h.writeFilestat(out, filetypeDirectory, 0, time.Time{})
		return errnoSuccess
	}
	e := h.entry(fd)
	if e == nil {
		return errnoBadf
	}
	fi, err := e.file.Stat()
	if err != nil {
		return toErrno(err)
	}
	h.writeFilestat(out, filetype(fi.Mode()), uint64(fi.Size()), fi.ModTime())
	return errnoSuccess
}

// resolveGuest maps (dirfd, rel) to either a clean path inside wktMount or a
// "/"-rooted guest path.
func (h *Host) resolveGuest(dirfd, ptr, n int32) (virtual bool, guest string, en int32) {
	rel := h.str(ptr, n)
	if strings.IndexByte(rel, 0) >= 0 {
		return false, "", errnoInval
	}
	var base string
	switch dirfd {
	case rootFD:
		base = "/"
	case wktFD:
		virtual = true
		base = "."
	default:
		e := h.entry(dirfd)
		if e == nil {
			return false, "", errnoBadf
		}
		virtual = e.virtual
		base = e.name
	}
	if virtual {
		joined := rel
		if base != "." {
			joined = base + "/" + rel
		}
		cleaned := path.Clean(joined)
		if !fs.ValidPath(cleaned) {
			return true, "", errnoNotcapable
		}
		return true, cleaned, errnoSuccess
	}
	if rel == "." || rel == "" {
		return false, base, errnoSuccess
	}
	// Keep ".." intact so the host OS resolves it through symlinks
	// identically to native protoc.
	if base == "/" {
		return false, "/" + strings.TrimLeft(rel, "/"), errnoSuccess
	}
	return false, base + "/" + rel, errnoSuccess
}

func (h *Host) Xpath_filestat_get(dirfd, flags, ptr, n, out int32) int32 {
	virtual, guest, en := h.resolveGuest(dirfd, ptr, n)
	if en != errnoSuccess {
		return en
	}
	var fi fs.FileInfo
	var err error
	if virtual {
		if h.opts.WKT == nil {
			return errnoNoent
		}
		fi, err = fs.Stat(h.opts.WKT, guest)
	} else if flags&lookupSymlinkFollow != 0 {
		fi, err = os.Stat(guest)
	} else {
		fi, err = os.Lstat(guest)
	}
	if err != nil {
		return toErrno(err)
	}
	h.writeFilestat(out, filetype(fi.Mode()), uint64(fi.Size()), fi.ModTime())
	return errnoSuccess
}

func (h *Host) Xpath_open(dirfd, dirflags, ptr, n, oflags int32, rightsBase, _ int64, fdflags, out int32) int32 {
	virtual, guest, en := h.resolveGuest(dirfd, ptr, n)
	if en != errnoSuccess {
		return en
	}
	if virtual {
		// wasi-libc masks rightsBase against wktFD's read-only inheriting
		// rights, so O_WRONLY arrives with both read and write bits cleared.
		if oflags&(oflagsCreat|oflagsTrunc|oflagsExcl) != 0 ||
			rightsBase&writeRights != 0 ||
			(rightsBase&rightFdRead == 0 && oflags&oflagsDirectory == 0) {
			return errnoRofs
		}
		if h.opts.WKT == nil {
			return errnoNoent
		}
		f, err := h.opts.WKT.Open(guest)
		if err != nil {
			return toErrno(err)
		}
		return h.finishOpen(f, guest, true, oflags, out)
	}

	wantRead := rightsBase&rightFdRead != 0
	wantWrite := rightsBase&rightFdWrite != 0
	var flag int
	switch {
	case wantRead && wantWrite:
		flag = os.O_RDWR
	case wantWrite:
		flag = os.O_WRONLY
	default:
		flag = os.O_RDONLY
	}
	if oflags&oflagsCreat != 0 {
		flag |= os.O_CREATE
	}
	if oflags&oflagsExcl != 0 {
		flag |= os.O_EXCL
	}
	if oflags&oflagsTrunc != 0 {
		flag |= os.O_TRUNC
	}
	if fdflags&fdflagsAppend != 0 {
		flag |= os.O_APPEND
	}
	if fdflags&fdflagsSync != 0 {
		flag |= os.O_SYNC
	}
	if dirflags&lookupSymlinkFollow == 0 {
		flag |= syscall.O_NOFOLLOW
	}

	f, err := os.OpenFile(guest, flag, 0o666)
	if err != nil {
		// FreeBSD returns EMLINK instead of ELOOP when O_NOFOLLOW hits a symlink.
		if runtime.GOOS == "freebsd" && dirflags&lookupSymlinkFollow == 0 && errors.Is(err, syscall.EMLINK) {
			return errnoLoop
		}
		return toErrno(err)
	}
	return h.finishOpen(f, guest, false, oflags, out)
}

func (h *Host) finishOpen(f fs.File, name string, virtual bool, oflags, out int32) int32 {
	if oflags&oflagsDirectory != 0 {
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return toErrno(err)
		}
		if !fi.IsDir() {
			f.Close()
			return errnoNotdir
		}
	}
	fd := h.alloc(&fdEntry{virtual: virtual, name: name, file: f})
	h.put32(out, uint32(fd))
	return errnoSuccess
}

func (h *Host) Xpath_create_directory(dirfd, ptr, n int32) int32 {
	virtual, guest, en := h.resolveGuest(dirfd, ptr, n)
	if en != errnoSuccess {
		return en
	}
	if virtual {
		return errnoRofs
	}
	return toErrno(os.Mkdir(guest, 0o777))
}

func (h *Host) Xpath_readlink(dirfd, ptr, n, buf, bufLen, out int32) int32 {
	virtual, guest, en := h.resolveGuest(dirfd, ptr, n)
	if en != errnoSuccess {
		return en
	}
	// protoc only calls readlink on /proc/self/exe to locate default includes.
	if !virtual && path.Clean(guest) == procSelfExe {
		c := copy(h.Slice(buf, bufLen), virtualExe)
		h.put32(out, uint32(c))
		return errnoSuccess
	}
	return errnoInval
}

func (h *Host) Xfd_close(fd int32) int32 {
	e := h.entry(fd)
	if e == nil {
		return errnoBadf
	}
	h.fds[fd] = nil
	h.free = append(h.free, fd)
	return toErrno(e.file.Close())
}

func (h *Host) iovecs(iovs, count int32, fn func([]byte) (int, error)) (int, error) {
	if count < 0 {
		return 0, fs.ErrInvalid
	}
	table := h.slice64(uint64(uint32(iovs)), uint64(uint32(count))*8)
	total := 0
	for i := range uint32(count) {
		ptr := binary.LittleEndian.Uint32(table[i*8:])
		l := binary.LittleEndian.Uint32(table[i*8+4:])
		if l == 0 {
			continue
		}
		n, err := fn(h.sliceU(ptr, l))
		total += n
		if err != nil {
			return total, err
		}
		if n < int(l) {
			break
		}
	}
	return total, nil
}

func (h *Host) Xfd_read(fd, iovs, count, out int32) int32 {
	var r io.Reader
	if fd == 0 {
		r = h.opts.Stdin
	} else if e := h.entry(fd); e != nil {
		r = e.file
	} else {
		return errnoBadf
	}
	n, err := h.iovecs(iovs, count, func(b []byte) (int, error) {
		// Retry (0, nil) reads per the io.Reader contract so they are not
		// misinterpreted as EOF.
		for range maxConsecutiveEmptyReads {
			n, err := r.Read(b)
			if n != 0 || err != nil {
				return n, err
			}
		}
		return 0, io.ErrNoProgress
	})
	if err != nil && !errors.Is(err, io.EOF) && n == 0 {
		// embed.FS and fstest.MapFS directories do not return EISDIR on Read.
		if f, ok := r.(fs.File); ok {
			if fi, serr := f.Stat(); serr == nil && fi.IsDir() {
				return errnoIsdir
			}
		}
		return toErrno(err)
	}
	h.put32(out, uint32(n))
	return errnoSuccess
}

func (h *Host) Xfd_write(fd, iovs, count, out int32) int32 {
	var w io.Writer
	switch fd {
	case 1:
		w = h.opts.Stdout
	case 2:
		w = h.opts.Stderr
	default:
		e := h.entry(fd)
		if e == nil {
			return errnoBadf
		}
		var ok bool
		w, ok = e.file.(io.Writer)
		if !ok {
			return errnoRofs
		}
	}
	n, err := h.iovecs(iovs, count, w.Write)
	if err != nil && n == 0 {
		return toErrno(err)
	}
	h.put32(out, uint32(n))
	return errnoSuccess
}

func (h *Host) Xfd_seek(fd int32, offset int64, whence, out int32) int32 {
	if fd >= 0 && fd <= 2 {
		return errnoSpipe
	}
	if whence < io.SeekStart || whence > io.SeekEnd {
		return errnoInval
	}
	e := h.entry(fd)
	if e == nil {
		return errnoBadf
	}
	s, ok := e.file.(io.Seeker)
	if !ok {
		if fi, err := e.file.Stat(); err == nil && fi.IsDir() {
			return errnoIsdir
		}
		return errnoSpipe
	}
	pos, err := s.Seek(offset, int(whence))
	if err != nil {
		return toErrno(err)
	}
	h.put64(out, uint64(pos))
	return errnoSuccess
}
