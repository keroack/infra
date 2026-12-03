import 'package:dart_tui/dart_tui.dart';
import 'package:__PACKAGE_NAME__/__PACKAGE_NAME__.dart';
import 'package:test/test.dart';

void main() {
  test('standard view exposes title, state, dimensions, and help', () {
    final view = renderCounter(CounterState.initial(width: 80, height: 24));

    expect(view, contains(projectTitle));
    expect(view, contains('Counter: 0'));
    expect(view, contains('Status: Ready'));
    expect(view, contains('Terminal: 80 x 24'));
    expect(view, contains('Ctrl+C'));
  });

  for (final width in <int>[1, 12, 39, 40, 71, 72, 144]) {
    test('rendered lines fit width $width', () {
      final view = renderCounter(CounterState.initial(width: width, height: 24));

      for (final line in view.split('\n')) {
        expect(getWidth(line), lessThanOrEqualTo(width));
      }
    });
  }

  for (final height in <int>[1, 2, 3, 4, 5, 24]) {
    test('rendered output fits height $height', () {
      final view = renderCounter(CounterState.initial(width: 80, height: height));

      expect(view.split('\n'), hasLength(lessThanOrEqualTo(height)));
    });
  }
}
