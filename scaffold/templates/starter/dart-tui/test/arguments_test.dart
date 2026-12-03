import 'package:__PACKAGE_NAME__/__PACKAGE_NAME__.dart';
import 'package:test/test.dart';

void main() {
  test('no arguments starts the application', () {
    expect(parseArguments(const <String>[]).mode, LaunchMode.run);
  });

  test('help takes precedence over unsupported arguments', () {
    final parsed = parseArguments(const <String>['unexpected', '--help']);

    expect(parsed.mode, LaunchMode.help);
    expect(parsed.error, isNull);
  });

  test('version alone reports the version the build defines', () {
    expect(parseArguments(const <String>['--version']).mode, LaunchMode.version);
    expect(parseArguments(const <String>['--version', 'other']).mode, LaunchMode.invalid);
    expect(projectVersion, 'unversioned');
  });

  test('the first unsupported argument is reported', () {
    final parsed = parseArguments(const <String>['unexpected', 'other']);

    expect(parsed.mode, LaunchMode.invalid);
    expect(parsed.error, 'Unexpected argument: unexpected');
  });
}
