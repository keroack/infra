import 'package:test/test.dart';

void main() {
  test('calls the metered API', () {}, tags: 'billable');
  test('reads the user service', () {}, tags: 'host');
  test('reads its golden file', () {}, tags: 'contract');
}
