#include "google/protobuf/compiler/subprocess.h"

#include <cstdint>
#include <cstdlib>
#include <limits>
#include <string>

#include "absl/strings/escaping.h"
#include "absl/strings/str_cat.h"
#include "absl/types/span.h"
#include "google/protobuf/io/printer.h"
#include "google/protobuf/message.h"

#define WASM_IMPORT(mod, name) \
  __attribute__((import_module(mod), import_name(name)))

extern "C" {
// Invokes a protoc plugin on the Go host. argv is NUL-separated (program
// followed by optional arguments). flags bit 0 selects EXACT_NAME (instead of
// SEARCH_PATH), and bit 1 reports that PROTOC_CODEGEN_TRACE is set in the
// guest environment. Returns the response byte length (>= 0) on success, or
// -(err_len + 1) on failure.
WASM_IMPORT("env", "run_plugin")
int32_t host_run_plugin(const char* argv, int32_t argv_len, int32_t flags,
                        const char* req, int32_t req_len);

WASM_IMPORT("env", "read_plugin_out")
void host_read_plugin_out(char* dst, int32_t len);
}

namespace {

constexpr int32_t kFlagExactName = 1 << 0;
constexpr int32_t kFlagCodegenTrace = 1 << 1;

// CommandLineInterface runs one plugin at a time, calling Start then
// Communicate synchronously, so one pending slot avoids patching subprocess.h.
std::string g_argv;
int32_t g_flags = 0;

}  // namespace

namespace google {
namespace protobuf {
namespace compiler {

Subprocess::Subprocess()
    : child_pid_(-1), child_stdin_(-1), child_stdout_(-1) {}

Subprocess::~Subprocess() = default;

void Subprocess::Start(const std::string& program, SearchMode search_mode,
                       absl::Span<const std::string> args) {
  g_argv = program;
  for (const auto& arg : args) {
    g_argv.push_back('\0');
    g_argv.append(arg);
  }
  g_flags = search_mode == EXACT_NAME ? kFlagExactName : 0;
  // --enable_codegen_trace calls setenv in the guest so plugins inherit it.
  if (std::getenv(io::Printer::kProtocCodegenTrace.data()) != nullptr) {
    g_flags |= kFlagCodegenTrace;
  }
  child_pid_ = 1;
}

bool Subprocess::Communicate(const Message& input, Message* output,
                             std::string* error) {
  if (child_pid_ < 0) {
    *error = "Must call Start() first.";
    return false;
  }
  child_pid_ = -1;

  std::string req;
  if (!input.SerializeToString(&req)) {
    *error = "Failed to serialize request.";
    return false;
  }
  constexpr size_t kMaxI32 =
      static_cast<size_t>(std::numeric_limits<int32_t>::max());
  if (g_argv.size() > kMaxI32 || req.size() > kMaxI32) {
    *error = "Plugin request exceeds 2 GiB limit.";
    return false;
  }

  int32_t rc = host_run_plugin(g_argv.data(),
                               static_cast<int32_t>(g_argv.size()), g_flags,
                               req.data(), static_cast<int32_t>(req.size()));
  if (rc < 0) {
    // Add 1 before negating so INT32_MIN cannot overflow signed int32_t.
    uint32_t elen = static_cast<uint32_t>(-(rc + 1));
    error->assign(static_cast<size_t>(elen), '\0');
    if (elen > 0) {
      host_read_plugin_out(error->data(), static_cast<int32_t>(elen));
    }
    return false;
  }

  std::string resp(static_cast<size_t>(rc), '\0');
  if (rc > 0) {
    host_read_plugin_out(resp.data(), rc);
  }
  if (!output->ParseFromString(resp)) {
    *error =
        absl::StrCat("Plugin output is unparseable: ", absl::CEscape(resp));
    return false;
  }
  return true;
}

}  // namespace compiler
}  // namespace protobuf
}  // namespace google
