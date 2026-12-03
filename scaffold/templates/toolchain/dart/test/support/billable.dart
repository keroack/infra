import 'dart:io';

void requireBillableTestsEnabled() {
  if (Platform.environment['KEROACK_BILLABLE_TESTS'] != '1') {
    throw StateError('Billable tests require KEROACK_BILLABLE_TESTS=1.');
  }
}
