import 'dart:io';

enum HostPlatform { windows, macos, linux, unsupported }

final class TerminalSize {
  const TerminalSize(this.width, this.height);

  final int width;
  final int height;

  @override
  bool operator ==(Object other) =>
      other is TerminalSize && other.width == width && other.height == height;

  @override
  int get hashCode => Object.hash(width, height);
}

final class TerminalInputMode {
  const TerminalInputMode({required this.lineMode, required this.echoMode});

  final bool lineMode;
  final bool echoMode;
}

abstract interface class TerminalIo {
  HostPlatform get platform;
  bool get hasTerminalInput;
  bool get hasTerminalOutput;
  TerminalSize? get size;
  TerminalInputMode snapshotInputMode();
  void setInputLineMode(bool enabled);
  void setInputEchoMode(bool enabled);
  void writeOutput(String value);
  void writeError(String value);
}

final class StdTerminalIo implements TerminalIo {
  @override
  HostPlatform get platform {
    if (Platform.isWindows) {
      return HostPlatform.windows;
    }
    if (Platform.isMacOS) {
      return HostPlatform.macos;
    }
    if (Platform.isLinux) {
      return HostPlatform.linux;
    }
    return HostPlatform.unsupported;
  }

  @override
  bool get hasTerminalInput => stdin.hasTerminal;

  @override
  bool get hasTerminalOutput => stdout.hasTerminal;

  @override
  TerminalSize? get size {
    if (!hasTerminalOutput) {
      return null;
    }
    try {
      return TerminalSize(stdout.terminalColumns, stdout.terminalLines);
    } on StdoutException {
      return null;
    }
  }

  @override
  TerminalInputMode snapshotInputMode() =>
      TerminalInputMode(lineMode: stdin.lineMode, echoMode: stdin.echoMode);

  @override
  void setInputLineMode(bool enabled) => stdin.lineMode = enabled;

  @override
  void setInputEchoMode(bool enabled) => stdin.echoMode = enabled;

  @override
  void writeOutput(String value) => stdout.write(value);

  @override
  void writeError(String value) => stderr.write(value);
}
