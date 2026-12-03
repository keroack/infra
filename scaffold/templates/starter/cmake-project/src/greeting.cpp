#include "greeting.hpp"

std::string greeting(std::string_view name) {
  return "Hello from " + std::string(name) + ".";
}
