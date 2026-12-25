# Releasing

`github.com/msuozzo/go-protoc` is a single published CLI-only Go module with
zero external dependencies. `e2e/` is an unpublished test module (excluded from
the root module zip by `go`) that pulls in `google.golang.org/protobuf` to
exercise `protoc-gen-go` and `go generate`.

## Versioning

Tags follow `v0.MM.PP`, matching the upstream `protoc` release (for example
`v0.37.1` for `protoc` 37.1). Wrapper, build, and toolchain changes normally
wait for the next upstream `protoc` release (callers can pin `main` via a
pseudo-version in the meantime). If a standalone release on the same `protoc`
version is ever strictly necessary (for example for a `wasm2go` update or an
urgent fix), switch the scheme forward to `v0.MMPP.N` (such as `v0.3701.1`,
which sorts above `v0.37.1`) or `v1`.

## Steps

1. Update the pinned versions and tarball SHA-256 checksums in
   `build/Dockerfile` (base image tags, `PROTOBUF_VERSION`, `ABSL_VERSION`,
   `WASM2GO_VERSION`, wasi-sdk, and binaryen). When upgrading wasi-sdk, also
   update `WASI_LIBC_COMMIT` and `LLVM_COMMIT` to match that release's `src/`
   submodules.
2. Update the remaining version references:
   - native `protoc` version and release zip SHA-256s in
     `.github/workflows/ci.yml`
   - version mentions in `README.md`
3. Regenerate with `go generate ./...` (requires Docker). CI regenerates and
   fails if the output differs from the committed files.
4. Run `go test ./...` and `(cd e2e && go test ./...)`.
5. Push to `main`, wait for CI to pass, then tag `v0.MM.PP` and push the tag.
