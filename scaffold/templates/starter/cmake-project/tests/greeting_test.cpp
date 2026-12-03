#include <cstdlib>
#include <iostream>

#include "greeting.hpp"

int main() {
  if (greeting("demo") != "Hello from demo.") {
    std::cerr << "greeting(\"demo\") = " << greeting("demo") << '\n';
    return EXIT_FAILURE;
  }
  return EXIT_SUCCESS;
}
