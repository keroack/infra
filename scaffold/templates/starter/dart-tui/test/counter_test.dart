import 'dart:async';

import 'package:dart_tui/dart_tui.dart';
import 'package:__PACKAGE_NAME__/__PACKAGE_NAME__.dart';
import 'package:test/test.dart';

void main() {
  group('counter reducer', () {
    late CounterState initial;

    setUp(() {
      initial = CounterState.initial(width: 80, height: 24);
    });

    test('transitions are immutable', () {
      final increased = reduceCounter(initial, const IncrementCounter());
      final decreased = reduceCounter(increased, const DecrementCounter());
      final reset = reduceCounter(
        reduceCounter(decreased, const IncrementCounter()),
        const ResetCounter(),
      );

      expect(initial.count, 0);
      expect(increased.count, 1);
      expect(increased.status, CounterStatus.increased);
      expect(decreased.count, 0);
      expect(decreased.status, CounterStatus.decreased);
      expect(reset.count, 0);
      expect(reset.status, CounterStatus.reset);
    });

    test('resize dimensions are kept positive', () {
      final resized = reduceCounter(initial, const ResizeTerminal(0, -4));

      expect(resized.width, 1);
      expect(resized.height, 1);
    });

    test('quit intents remain distinct', () {
      expect(reduceCounter(initial, const QuitNormally()).exitIntent, ExitIntent.normal);
      expect(reduceCounter(initial, const InterruptApplication()).exitIntent, ExitIntent.interrupt);
    });
  });

  group('terminal model', () {
    test('arrow and character controls update state', () {
      final model = CounterTuiModel(CounterState.initial(width: 80, height: 24));

      final (afterArrow, arrowCommand) = model.update(KeyPressMsg(const TeaKey(code: KeyCode.up)));
      final (afterMinus, minusCommand) = afterArrow.update(
        KeyPressMsg(const TeaKey(code: KeyCode.rune, text: '-')),
      );

      expect((afterArrow as CounterTuiModel).state.count, 1);
      expect(arrowCommand, isNull);
      expect((afterMinus as CounterTuiModel).state.count, 0);
      expect(minusCommand, isNull);
    });

    test('release events are ignored', () {
      final model = CounterTuiModel(CounterState.initial(width: 80, height: 24));

      final (next, command) = model.update(KeyReleaseMsg(const TeaKey(code: KeyCode.up)));

      expect(identical(next, model), isTrue);
      expect(command, isNull);
    });

    test('resize events update view dimensions', () {
      final model = CounterTuiModel(CounterState.initial(width: 80, height: 24));

      final (next, command) = model.update(WindowSizeMsg(101, 37));

      expect((next as CounterTuiModel).state.width, 101);
      expect(next.state.height, 37);
      expect(command, isNull);
    });

    test('uppercase reset and quit bytes are supported', () {
      expect(
        actionForMessage(KeyPressMsg(const TeaKey(code: KeyCode.rune, text: 'R'))),
        isA<ResetCounter>(),
      );
      expect(
        actionForMessage(KeyPressMsg(const TeaKey(code: KeyCode.rune, text: 'Q'))),
        isA<QuitNormally>(),
      );
    });

    test('normal quit and raw Ctrl+C request graceful shutdown', () async {
      final model = CounterTuiModel(CounterState.initial(width: 80, height: 24));

      final (quitModel, quitCommand) = model.update(
        KeyPressMsg(const TeaKey(code: KeyCode.rune, text: 'q')),
      );
      final (interruptModel, interruptCommand) = model.update(
        KeyPressMsg(const TeaKey(code: KeyCode.rune, text: 'c', modifiers: <KeyMod>{KeyMod.ctrl})),
      );

      expect((quitModel as CounterTuiModel).state.exitIntent, ExitIntent.normal);
      expect(await Future<Msg?>.value(quitCommand!()), isA<QuitMsg>());
      expect((interruptModel as CounterTuiModel).state.exitIntent, ExitIntent.interrupt);
      expect(await Future<Msg?>.value(interruptCommand!()), isA<QuitMsg>());
    });
  });
}
