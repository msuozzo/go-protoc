# Builder for go-protoc: protoc's CLI driver and libprotobuf compiled for
# wasm32-wasip1 and translated to Go by wasm2go. build/regen.sh builds this
# image when it is missing and runs /work/build/build.sh with the repository
# mounted at /work. Each run compiles everything from scratch and rewrites
# internal/wasm, cmd/protoc/wkt, and third_party/*/LICENSE.
#
# Tarballs are pinned by SHA-256, fetched licenses by commit or tag, base
# images by tag, and wasm2go by the Go checksum database. Only the
# apt-installed build tools (not linked into the output) float.

ARG WASM2GO_VERSION=v0.5.0
ARG PROTOBUF_VERSION=37.1
ARG ABSL_VERSION=20260817.0

# ---------- wasm2go ----------
FROM --platform=linux/amd64 golang:1.27.4-alpine AS go

ARG WASM2GO_VERSION
RUN CGO_ENABLED=0 go install -trimpath -ldflags='-s -w' \
	"github.com/ncruces/wasm2go@${WASM2GO_VERSION}"

# ---------- toolchains and sources ----------
FROM --platform=linux/amd64 debian:bookworm-slim AS fetch
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates cmake curl ninja-build \
 && rm -rf /var/lib/apt/lists/*

ARG WASI_SDK_VERSION=34.0
ARG WASI_SDK_SHA256=b761e3a0721dbae9c09a0059e5fdb2bf917d1b4a8a7b430fb3b5aafb0984b2c4
RUN curl -fsSL -o /tmp/wasi-sdk.tgz "https://github.com/WebAssembly/wasi-sdk/releases/download/wasi-sdk-${WASI_SDK_VERSION%.*}/wasi-sdk-${WASI_SDK_VERSION}-x86_64-linux.tar.gz"; \
	echo "${WASI_SDK_SHA256}  /tmp/wasi-sdk.tgz" | sha256sum -c -; \
	mkdir -p /build/tools/wasi-sdk; \
	tar xzf /tmp/wasi-sdk.tgz -C /build/tools/wasi-sdk --strip-components=1; \
	rm /tmp/wasi-sdk.tgz; \
	rm -rf /build/tools/wasi-sdk/share/{man,doc,misc} /build/tools/wasi-sdk/lib/{cmake,pkgconfig} \
		/build/tools/wasi-sdk/lib/liblldb.so* /build/tools/wasi-sdk/bin/lldb*

ARG BINARYEN_VERSION=133
ARG BINARYEN_SHA256=2dc9c7813f5375db93d96ead4b78222fcc3e2677bbb832297af4797782a37489
RUN curl -fsSL -o /tmp/binaryen.tgz "https://github.com/WebAssembly/binaryen/releases/download/version_${BINARYEN_VERSION}/binaryen-version_${BINARYEN_VERSION}-x86_64-linux.tar.gz"; \
	echo "${BINARYEN_SHA256}  /tmp/binaryen.tgz" | sha256sum -c -; \
	mkdir -p /build/tools/binaryen; \
	tar xzf /tmp/binaryen.tgz -C /build/tools/binaryen --strip-components=1; \
	rm /tmp/binaryen.tgz; \
	find /build/tools/binaryen/bin -type f ! -name wasm-opt -delete

# Unmodified Protocol Buffers release source.
ARG PROTOBUF_VERSION
ARG PROTOBUF_SHA256=860ce50b453364b758cec7edd13d9adbb999e00eca5a535bc5bbe5c0d2e7cb61
RUN curl -fsSL -o /tmp/protobuf.tgz "https://github.com/protocolbuffers/protobuf/releases/download/v${PROTOBUF_VERSION}/protobuf-${PROTOBUF_VERSION}.tar.gz"; \
	echo "${PROTOBUF_SHA256}  /tmp/protobuf.tgz" | sha256sum -c -; \
	mkdir -p /build/src; \
	tar xzf /tmp/protobuf.tgz -C /build/src; \
	rm /tmp/protobuf.tgz

# Unmodified Abseil C++ LTS. 20260817.0 is chosen over protobuf's default
# 20250814.1 because it enables ABSL_HAVE_MMAP under _WASI_EMULATED_MMAN
# without patching absl/base/config.h.
ARG ABSL_VERSION
ARG ABSL_SHA256=f7e05179df39c45434cad433f5783840bb3788ef322976f9138bc6b72b3a107d
RUN curl -fsSL -o /tmp/absl.tgz "https://github.com/abseil/abseil-cpp/releases/download/${ABSL_VERSION}/abseil-cpp-${ABSL_VERSION}.tar.gz"; \
	echo "${ABSL_SHA256}  /tmp/absl.tgz" | sha256sum -c -; \
	tar xzf /tmp/absl.tgz -C /build/src; \
	rm /tmp/absl.tgz

# wasi-libc notices matching the src/wasi-libc submodule in wasi-sdk 34.
ARG WASI_LIBC_COMMIT=2e6fb9d8ee0cdf9e431fbcabe8af3115de000a13
RUN { \
		echo "wasi-libc (https://github.com/WebAssembly/wasi-libc), as built into"; \
		echo "wasi-sdk ${WASI_SDK_VERSION%.*}: commit ${WASI_LIBC_COMMIT}."; \
		for f in LICENSE LICENSE-MIT libc-top-half/musl/COPYRIGHT libc-bottom-half/cloudlibc/LICENSE; do \
			printf '\n----------------------------------------------------------------------\n\n%s:\n\n' "$f"; \
			curl -fsSL "https://raw.githubusercontent.com/WebAssembly/wasi-libc/${WASI_LIBC_COMMIT}/$f"; \
		done; \
	} > /build/src/LICENSE.wasi-libc

# LLVM runtime notices (libc++, libc++abi, compiler-rt) matching the
# src/llvm-project submodule in wasi-sdk 34.
ARG LLVM_COMMIT=895aa2c896ada719451be2e3673c83da8ddf1141
RUN { \
		echo "LLVM runtime libraries (libc++, libc++abi, compiler-rt) from"; \
		echo "https://github.com/llvm/llvm-project, as built into wasi-sdk ${WASI_SDK_VERSION%.*}:"; \
		echo "commit ${LLVM_COMMIT}."; \
		for f in libcxx/LICENSE.TXT libcxxabi/LICENSE.TXT compiler-rt/LICENSE.TXT; do \
			printf '\n----------------------------------------------------------------------\n\n%s:\n\n' "$f"; \
			curl -fsSL "https://raw.githubusercontent.com/llvm/llvm-project/${LLVM_COMMIT}/$f"; \
		done; \
	} > /build/src/LICENSE.llvm

# wasm2go license notice covering the runtime helpers emitted into module.go.
ARG WASM2GO_VERSION
RUN curl -fsSL -o /build/src/LICENSE.wasm2go \
		"https://raw.githubusercontent.com/ncruces/wasm2go/${WASM2GO_VERSION}/LICENSE"

# ---------- builder ----------
FROM fetch

COPY --from=go /go/bin/wasm2go /usr/local/bin/wasm2go

ENV LC_ALL=C
ENV TZ=UTC
ENV SOURCE_DATE_EPOCH=0

ARG PROTOBUF_VERSION
ARG ABSL_VERSION
ENV PROTOBUF_VERSION=${PROTOBUF_VERSION}
ENV ABSL_VERSION=${ABSL_VERSION}

ENTRYPOINT ["/work/build/build.sh"]
