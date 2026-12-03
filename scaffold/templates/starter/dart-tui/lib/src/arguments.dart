enum LaunchMode { run, help, version, invalid }

final class ParsedArguments {
  const ParsedArguments(this.mode, {this.error});

  final LaunchMode mode;
  final String? error;
}

ParsedArguments parseArguments(List<String> arguments) {
  if (arguments.any((argument) => argument == '--help' || argument == '-h')) {
    return const ParsedArguments(LaunchMode.help);
  }
  if (arguments.length == 1 && arguments.single == '--version') {
    return const ParsedArguments(LaunchMode.version);
  }
  if (arguments.isEmpty) {
    return const ParsedArguments(LaunchMode.run);
  }
  return ParsedArguments(LaunchMode.invalid, error: 'Unexpected argument: ${arguments.first}');
}

/// The version the build was given: MAJOR.MINOR.PATCH+<oid>[.dirty], which a lane passes as
/// `dart compile exe -DPROJECT_VERSION=...` from version.txt and the commit.
const String projectVersion = String.fromEnvironment(
  'PROJECT_VERSION',
  defaultValue: 'unversioned',
);

const String usageText = '''
__PROJECT_TITLE__

Usage: __PACKAGE_NAME__ [--help | --version]

Controls:
  Up, Right, or +   Increase the counter
  Down, Left, or -  Decrease the counter
  R                 Reset the counter
  Q                 Quit normally
  Ctrl+C            Cancel

Supported platforms: Windows, macOS, and Linux.
''';
