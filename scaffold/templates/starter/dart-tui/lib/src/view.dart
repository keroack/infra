import 'package:dart_tui/dart_tui.dart';

import 'counter.dart';

String renderCounter(CounterState state) {
  final width = state.width.clamp(1, 10000);
  final height = state.height.clamp(1, 10000);
  final lines = switch ((width, state.height)) {
    (_, < 5) => <String>[
      '$projectTitle | ${state.count}',
      '${_statusLabel(state.status)} | ${state.width} x ${state.height}',
      '+/- change | r reset | q quit',
    ],
    (>= 72, _) => <String>[
      projectTitle,
      '',
      'Counter: ${state.count}    Status: ${_statusLabel(state.status)}',
      'Terminal: ${state.width} x ${state.height}',
      '',
      'Arrows or +/- change  •  R resets  •  Q quits  •  Ctrl+C cancels',
    ],
    (>= 40, _) => <String>[
      projectTitle,
      'Counter: ${state.count}',
      'Status: ${_statusLabel(state.status)}',
      'Terminal: ${state.width} x ${state.height}',
      'Arrows or +/- change',
      'R resets  •  Q quits  •  Ctrl+C cancels',
    ],
    _ => <String>[
      projectTitle,
      'Count ${state.count} | ${_statusLabel(state.status)}',
      'Terminal: ${state.width} x ${state.height}',
      'Arrows/+/- change',
      'R reset | Q quit',
      'Ctrl+C cancel',
    ],
  };
  return lines.take(height).map((line) => truncate(line, width)).join('\n');
}

String _statusLabel(CounterStatus status) => switch (status) {
  CounterStatus.ready => 'Ready',
  CounterStatus.increased => 'Increased',
  CounterStatus.decreased => 'Decreased',
  CounterStatus.reset => 'Reset',
};
