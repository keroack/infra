import 'dart:io';

import 'package:dart_tui/dart_tui.dart';
import 'package:__PACKAGE_NAME__/__PACKAGE_NAME__.dart';

const String _runtimeFailureMessage = 'injected runtime failure';

Future<void> main() async {
  exitCode = await TuiApplication(
    terminal: StdTerminalIo(),
    programHostFactory: _RuntimeFailureProgramHost.new,
  ).run();
}

final class _RuntimeFailureProgramHost implements ProgramHost {
  _RuntimeFailureProgramHost(Future<void> Function() cancellation)
    : _program = DartTuiProgramHost(cancellation);

  final DartTuiProgramHost _program;

  @override
  Future<Model> run(Model initial) => _program.run(_RuntimeFailureModel());

  @override
  void send(Msg msg) => _program.send(msg);

  @override
  Future<void> dispose() => _program.dispose();
}

final class _RuntimeFailureModel extends Model {
  @override
  (Model, Cmd?) update(Msg msg) {
    if (msg is KeyPressMsg) {
      throw StateError(_runtimeFailureMessage);
    }
    return (this, null);
  }

  @override
  View view() => View(content: '$projectTitle runtime failure probe', windowTitle: projectTitle);
}
