void requireBillableTestsEnabled() {
  if (const String.fromEnvironment('KEROACK_BILLABLE_TESTS') != '1') {
    throw StateError('Billable tests require --dart-define=KEROACK_BILLABLE_TESTS=1.');
  }
}
