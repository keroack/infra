Run `bash setup.sh development` once, on Linux: it provisions the project's tools and installs
the hooks. `CMakePresets.json` says how the project builds: the CMake lane runs its `default`
preset afresh (configure `build/`, build, then the light tests through CTest; a test's `LABELS`,
set in `tests/CMakeLists.txt`,
name its other mode: `contract`, `heavy`, `host`, `e2e`, `billable` or `quarantine`; a light test
writes nothing, which its lane refuses, so label such a test heavy), and editors read the same
presets.
The quality lane runs pre-commit, clang-format among its hooks.

Native here: a new configuration is a preset; `target_*` usage requirements carry each target's
flags, includes and definitions; `find_package` or `FetchContent` brings a dependency; CTest labels
and fixtures shape tests; `CMAKE_CONFIGURE_DEPENDS` decides when to configure again. An
`enum class` with a full `switch` carries variants: `-Wswitch-enum` is an error, so a switch over
an enumeration names every enumerator, whether or not it has a default label.
