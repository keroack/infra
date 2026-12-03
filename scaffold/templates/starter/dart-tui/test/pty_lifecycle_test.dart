@Tags(['heavy'])
library;

import 'dart:io';

import 'package:__PACKAGE_NAME__/__PACKAGE_NAME__.dart';
import 'package:test/test.dart';

void main() {
  final supported = Platform.isLinux || Platform.isMacOS;
  const executableName = '__PACKAGE_NAME__';

  test(
    'Unix PTY lifecycle restores state across resize, termination, and runtime failure',
    () async {
      final projectDirectory = Directory.current;
      final temporaryDirectory = await Directory.systemTemp.createTemp('$executableName pty ');
      final executable = File('${temporaryDirectory.path}${Platform.pathSeparator}$executableName');
      final failureExecutable = File(
        '${temporaryDirectory.path}${Platform.pathSeparator}$executableName-runtime-failure',
      );

      try {
        await compileExecutable(
          projectDirectory: projectDirectory,
          source: 'bin/$executableName.dart',
          destination: executable,
        );
        await compileExecutable(
          projectDirectory: projectDirectory,
          source: 'test/support/runtime_failure_driver.dart',
          destination: failureExecutable,
        );

        final result = await Process.run('uv', <String>[
          'run',
          '--locked',
          '--python',
          '3.14',
          'python',
          'test/support/pty_driver.py',
          executable.path,
          failureExecutable.path,
          projectTitle,
        ], workingDirectory: projectDirectory.path);
        expect(result.exitCode, 0, reason: '${result.stdout}\n${result.stderr}');
      } finally {
        if (temporaryDirectory.existsSync()) {
          await temporaryDirectory.delete(recursive: true);
        }
      }
    },
    skip: supported ? false : 'Unix PTYs are unavailable on Windows.',
    timeout: const Timeout(Duration(minutes: 2)),
  );
}

Future<void> compileExecutable({
  required Directory projectDirectory,
  required String source,
  required File destination,
}) async {
  final result = await Process.run(Platform.resolvedExecutable, <String>[
    'compile',
    'exe',
    source,
    '-o',
    destination.path,
  ], workingDirectory: projectDirectory.path);
  expect(result.exitCode, 0, reason: '${result.stdout}\n${result.stderr}');
}
