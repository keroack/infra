cmake_minimum_required(VERSION 3.28)
# version.txt's release is the project's version; CMake project(VERSION) takes numeric
# MAJOR.MINOR.PATCH and the executable reports MAJOR.MINOR.PATCH[-(alpha|beta|rc).N]+<oid>[.dirty].
# Outside a checkout PROJECT_GIT_OID names the commit.
file(READ version.txt release_raw)
string(REGEX REPLACE "\n$" "" release_raw "${release_raw}")
if(NOT release_raw MATCHES "^v((0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*))(-(alpha|beta|rc)\\.(0|[1-9][0-9]*))?$")
  message(FATAL_ERROR "version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line")
endif()
set(PROJECT_SEMVER "${CMAKE_MATCH_1}${CMAKE_MATCH_5}")
project(__PACKAGE_NAME__ VERSION ${CMAKE_MATCH_1} LANGUAGES CXX)

execute_process(
  COMMAND git rev-parse --short HEAD
  WORKING_DIRECTORY ${PROJECT_SOURCE_DIR}
  OUTPUT_VARIABLE commit OUTPUT_STRIP_TRAILING_WHITESPACE
  RESULT_VARIABLE outside ERROR_QUIET)
if(outside)
  set(commit "$ENV{PROJECT_GIT_OID}")
else()
  execute_process(
    COMMAND git status --porcelain
    WORKING_DIRECTORY ${PROJECT_SOURCE_DIR}
    OUTPUT_VARIABLE changes)
  if(changes)
    string(APPEND commit ".dirty")
  endif()
  # A commit, a branch switch or a new release configures again.
  execute_process(
    COMMAND git rev-parse --git-path HEAD --symbolic-full-name HEAD
    WORKING_DIRECTORY ${PROJECT_SOURCE_DIR}
    OUTPUT_VARIABLE heads OUTPUT_STRIP_TRAILING_WHITESPACE)
  string(REPLACE "\n" ";" heads "${heads}")
  list(GET heads 0 head)
  list(GET heads 1 branch)
  execute_process(
    COMMAND git rev-parse --git-path ${branch}
    WORKING_DIRECTORY ${PROJECT_SOURCE_DIR}
    OUTPUT_VARIABLE ref OUTPUT_STRIP_TRAILING_WHITESPACE)
  set_property(DIRECTORY APPEND PROPERTY CMAKE_CONFIGURE_DEPENDS version.txt ${head} ${ref})
endif()
if(commit STREQUAL "")
  message(FATAL_ERROR "a Git checkout or PROJECT_GIT_OID must name the commit")
endif()

set(CMAKE_CXX_STANDARD 23)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)
# No modules: scanning for them keeps sccache from caching a compile.
set(CMAKE_CXX_SCAN_FOR_MODULES OFF)
# A switch over an enumeration names every enumerator, whether or not it has a default label.
add_compile_options(-Werror=switch-enum)

add_library(greeting src/greeting.cpp)
target_include_directories(greeting PUBLIC include)

add_executable(__PACKAGE_NAME__ src/main.cpp)
target_link_libraries(__PACKAGE_NAME__ PRIVATE greeting)
# main.cpp greets the project by the name CMake knows it by, and reports its version.
target_compile_definitions(__PACKAGE_NAME__ PRIVATE PROJECT_NAME="${PROJECT_NAME}"
                                                    PROJECT_VERSION="${PROJECT_SEMVER}+${commit}")

enable_testing()
add_executable(greeting_test tests/greeting_test.cpp)
target_link_libraries(greeting_test PRIVATE greeting)
add_test(NAME greeting_test COMMAND greeting_test)
