#!/usr/bin/env bash
# Rebuilds internal/wasm, cmd/protoc/wkt, and third_party/*/LICENSE in /work.
# Invoked inside a fresh container created by build/regen.sh.
set -euo pipefail

out=/tmp/out
pb="/build/src/protobuf-${PROTOBUF_VERSION}"
absl="/build/src/abseil-cpp-${ABSL_VERSION}"

# Generate a shadow notices.h so --notices prints the exact licenses of the
# compiled-in components for every argv shape without patching protobuf or
# moving third_party/ out of the repository root.
mkdir -p "$out/include/google/protobuf/compiler"
sep=$'\n======================================================================\n\n'
{
	printf 'Protocol Buffers (https://github.com/protocolbuffers/protobuf)\n\n'
	cat "$pb/LICENSE"
	printf '%sAbseil C++ (https://github.com/abseil/abseil-cpp)\n\n' "$sep"
	cat "$absl/LICENSE"
	printf '%sutf8_range (https://github.com/protocolbuffers/utf8_range)\n\n' "$sep"
	cat "$pb/third_party/utf8_range/LICENSE"
	printf '%s' "$sep"
	cat /build/src/LICENSE.wasi-libc
	printf '%s' "$sep"
	cat /build/src/LICENSE.llvm
	printf '%swasm2go (https://github.com/ncruces/wasm2go)\n\n' "$sep"
	cat /build/src/LICENSE.wasm2go
} > "$out/notices.txt"
if grep -qF ')GOPROTOC"' "$out/notices.txt"; then
	echo "license text collides with raw string delimiter" >&2
	exit 1
fi
{
	printf '#ifndef GOOGLE_PROTOBUF_COMPILER_NOTICES_H__\n'
	printf '#define GOOGLE_PROTOBUF_COMPILER_NOTICES_H__\n\n'
	printf 'const char* notices_text = R"GOPROTOC('
	# command_line_interface.cc follows notices_text with std::endl.
	if [[ $(tail -c 1 "$out/notices.txt" | wc -l) -eq 1 ]]; then
		head -c -1 "$out/notices.txt"
	else
		cat "$out/notices.txt"
	fi
	printf ')GOPROTOC";\n\n'
	printf '#endif  // GOOGLE_PROTOBUF_COMPILER_NOTICES_H__\n'
} > "$out/include/google/protobuf/compiler/notices.h"

# Keep __FILE__ strings in ABSL_CHECK and ABSL_LOG short and deterministic.
wflags=(
	-Oz -g0 -DNDEBUG
	-fno-exceptions -ffunction-sections -fdata-sections
	-ffile-prefix-map=/build/src=src
	-D_WASI_EMULATED_SIGNAL
	-D_WASI_EMULATED_PROCESS_CLOCKS
	-D_WASI_EMULATED_GETPID
	-D_WASI_EMULATED_MMAN
)

cmake -G Ninja -S /work/build -B "$out" \
	-DCMAKE_TOOLCHAIN_FILE=/build/tools/wasi-sdk/share/cmake/wasi-sdk-p1.cmake \
	-DCMAKE_C_FLAGS="${wflags[*]}" \
	-DCMAKE_CXX_FLAGS="${wflags[*]} -fno-rtti" \
	-DPROTOBUF_SOURCE_DIR="$pb" \
	-DABSL_SOURCE_DIR="$absl"

cmake --build "$out" -j "$(nproc)" --target protoc_cli

# Leave the target-features section intact until wasm-opt reads it, then strip
# it here. Omit --low-memory-unused because --stack-first places the bottom of
# the shadow stack in the low 1 KiB of linear memory.
/build/tools/binaryen/bin/wasm-opt "$out/protoc_cli" -o "$out/protoc.wasm" \
	--converge -Oz \
	--strip-debug --strip-producers --strip-target-features

mkdir -p /work/internal/wasm
wasm2go -embed -pkg wasm -o /work/internal/wasm/module.go "$out/protoc.wasm"

# Copy the exact set of well-known-type .proto files installed by protobuf.
rm -rf /work/cmd/protoc/wkt
while IFS= read -r rel; do
	src=""
	for root in "$pb/src" "$pb/go" "$pb/csharp" "$pb/java/core/src/main/resources"; do
		if [[ -f "$root/$rel" ]]; then
			src="$root/$rel"
			break
		fi
	done
	if [[ -z "$src" ]]; then
		echo "missing well-known proto: $rel" >&2
		exit 1
	fi
	mkdir -p "/work/cmd/protoc/wkt/$(dirname "$rel")"
	cp "$src" "/work/cmd/protoc/wkt/$rel"
done < <(grep '\.proto$' "$pb/cmake/installed_include_golden.txt" | sort)

# Copy third-party license notices alongside the module.
mkdir -p \
	/work/third_party/protobuf \
	/work/third_party/abseil-cpp \
	/work/third_party/utf8_range \
	/work/third_party/wasi-libc \
	/work/third_party/llvm \
	/work/third_party/wasm2go
cp "$pb/LICENSE" /work/third_party/protobuf/LICENSE
cp "$absl/LICENSE" /work/third_party/abseil-cpp/LICENSE
cp "$pb/third_party/utf8_range/LICENSE" /work/third_party/utf8_range/LICENSE
cp /build/src/LICENSE.wasi-libc /work/third_party/wasi-libc/LICENSE
cp /build/src/LICENSE.llvm /work/third_party/llvm/LICENSE
cp /build/src/LICENSE.wasm2go /work/third_party/wasm2go/LICENSE
