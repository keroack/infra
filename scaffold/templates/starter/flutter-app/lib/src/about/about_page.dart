import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:go_router/go_router.dart';

import '../../l10n/app_localizations.dart';
import '../navigation/app_router.dart';

const _packageName = '__PACKAGE_NAME__';

/// The version the build was given: MAJOR.MINOR.PATCH+<oid>[.dirty], which a lane passes as
/// `--dart-define=PROJECT_VERSION=...` from version.txt and the commit.
const _projectVersion = String.fromEnvironment('PROJECT_VERSION', defaultValue: 'unversioned');

final class AboutPage extends StatelessWidget {
  const AboutPage({super.key});

  String _platformName(AppLocalizations localizations) {
    if (kIsWeb) {
      return localizations.platformWeb;
    }
    return switch (defaultTargetPlatform) {
      TargetPlatform.android => localizations.platformAndroid,
      TargetPlatform.fuchsia => localizations.platformFuchsia,
      TargetPlatform.iOS => localizations.platformIOS,
      TargetPlatform.linux => localizations.platformLinux,
      TargetPlatform.macOS => localizations.platformMacOS,
      TargetPlatform.windows => localizations.platformWindows,
    };
  }

  @override
  Widget build(BuildContext context) {
    final localizations = AppLocalizations.of(context);
    return ListView(
      restorationId: 'about-scroll',
      padding: const EdgeInsets.all(24),
      children: [
        Text(localizations.aboutHeading, style: Theme.of(context).textTheme.headlineMedium),
        const SizedBox(height: 12),
        Text(localizations.aboutDescription),
        const SizedBox(height: 24),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(24),
            child: SelectionArea(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  _InformationRow(label: localizations.packageLabel, value: _packageName),
                  const SizedBox(height: 16),
                  _InformationRow(label: localizations.versionLabel, value: _projectVersion),
                  const SizedBox(height: 16),
                  _InformationRow(
                    label: localizations.platformLabel,
                    value: _platformName(localizations),
                  ),
                ],
              ),
            ),
          ),
        ),
        const SizedBox(height: 24),
        Align(
          alignment: AlignmentDirectional.centerStart,
          child: OutlinedButton.icon(
            key: const Key('aboutReturnHome'),
            onPressed: () => context.goNamed(AppRoute.home.name),
            icon: const Icon(Icons.arrow_back),
            label: Text(localizations.returnHomeButtonLabel),
          ),
        ),
      ],
    );
  }
}

final class _InformationRow extends StatelessWidget {
  const _InformationRow({required this.label, required this.value});

  final String label;
  final String value;

  @override
  Widget build(BuildContext context) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(label, style: Theme.of(context).textTheme.labelLarge),
        const SizedBox(height: 4),
        Text(value, style: Theme.of(context).textTheme.bodyLarge),
      ],
    );
  }
}
