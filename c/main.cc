#include <unistd.h>

#include <cerrno>
#include <cstdio>
#include <cstdlib>
#include <cstring>

#include "absl/log/initialize.h"
#include "google/protobuf/compiler/command_line_interface.h"

int main(int argc, char* argv[]) {
  // wasi-libc starts with cwd at "/" and only links cwd-relative path
  // resolution when chdir is referenced.
  if (const char* pwd = std::getenv("PWD"); pwd != nullptr && pwd[0] != '\0') {
    if (chdir(pwd) != 0) {
      std::fprintf(stderr, "protoc: chdir %s: %s\n", pwd, std::strerror(errno));
      return 1;
    }
  }

  absl::InitializeLog();
  google::protobuf::compiler::CommandLineInterface cli;
  cli.AllowPlugins("protoc-");
  return cli.Run(argc, argv);
}
