# go-protoc

[![Go Reference](https://pkg.go.dev/badge/github.com/msuozzo/go-protoc/cmd/protoc.svg)](https://pkg.go.dev/github.com/msuozzo/go-protoc/cmd/protoc)
[![CI](https://github.com/msuozzo/go-protoc/actions/workflows/ci.yml/badge.svg)](https://github.com/msuozzo/go-protoc/actions/workflows/ci.yml)

go-protoc is the official [Protocol Buffers](https://protobuf.dev) compiler
(`protoc` 37.1) packaged as a pure Go CLI, with no cgo.

- **Pure Go.** Unmodified `protobuf` is compiled to WebAssembly and translated
  to Go source with [wasm2go](https://github.com/ncruces/wasm2go), so go-protoc
  builds with the standard Go toolchain and `CGO_ENABLED=0`. It uses no `unsafe`
  and needs no C++ compiler, no local `protoc` install, and no external
  dependencies.
- **Managed with `go tool`.** Keep `protoc` and `protoc-gen-go` in `go.mod` so
  local runs and CI use the same versions for reproducible code generation.

## Installation

Add `protoc` and `protoc-gen-go` as tool dependencies in your module:

```sh
go get -tool github.com/msuozzo/go-protoc/cmd/protoc
go get -tool google.golang.org/protobuf/cmd/protoc-gen-go
```

go-protoc requires Go 1.25 or later.

## Usage

Pass `--<lang>_prefix` so `protoc` runs the plugin pinned in your `go.mod`
rather than a global binary on `PATH`:

```go
//go:generate go tool protoc --go_prefix "go tool" --go_out=. --go_opt=paths=source_relative example.proto
```

Keep the space in `--go_prefix "go tool"`. `go generate` only strips quotes
around whole tokens, so `--go_prefix="go tool"` passes literal quotes.

Or run it without modifying `go.mod`:

```sh
go run github.com/msuozzo/go-protoc/cmd/protoc@latest \
  --go_prefix "go run" \
  --plugin=protoc-gen-go=google.golang.org/protobuf/cmd/protoc-gen-go@latest \
  --go_out=. --go_opt=paths=source_relative example.proto
```

## Notes

- **External generator plugins.** Every `--<lang>_out` flag (including
  `--cpp_out`, `--java_out`, and `--python_out`) runs a `protoc-gen-<lang>`
  plugin as a subprocess rather than linking built-in generators into the
  binary.
- **Compile time.** The first `go tool protoc` takes roughly 15 to 30 seconds
  to compile the generated Go, and later runs reuse the Go build cache. Normal
  `go build ./...` does not compile `tool` dependencies.
- **Platforms.** Unix only (CI tests Linux and macOS and cross-compiles for
  FreeBSD). Windows is not supported yet.

## Regenerating

The generated code is built in Docker from the pins in `build/Dockerfile`:

```sh
go generate ./...
```

See [RELEASING.md](RELEASING.md) for versioning and the upgrade checklist.

## License

go-protoc is licensed under the [MIT license](LICENSE). The generated code and
embedded well-known types include permissively licensed third-party code
(Protocol Buffers, Abseil C++, utf8_range, wasi-libc, LLVM runtime libraries,
and wasm2go runtime helpers). Their notices are stored in `third_party/` and
printed by `protoc --notices`.
