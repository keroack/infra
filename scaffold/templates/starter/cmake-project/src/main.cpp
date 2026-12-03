#include <iostream>
#include <string_view>

#include "greeting.hpp"

int main(int argc, char **argv) {
  if (argc == 2 && std::string_view(argv[1]) == "--version") {
    std::cout << PROJECT_VERSION << '\n';
    return 0;
  }
  std::cout << greeting(PROJECT_NAME) << '\n';
  return 0;
}
