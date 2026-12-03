import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:go_router/go_router.dart';

import '../../l10n/app_localizations.dart';

final class AppShell extends StatelessWidget {
  const AppShell({required this.navigationShell, super.key});

  static const double wideBreakpoint = 600;
  static const double maximumContentWidth = 960;

  final StatefulNavigationShell navigationShell;

  void _selectDestination(int index) {
    navigationShell.goBranch(index, initialLocation: index == navigationShell.currentIndex);
  }

  @override
  Widget build(BuildContext context) {
    final localizations = AppLocalizations.of(context);
    return LayoutBuilder(
      builder: (context, constraints) {
        final destinations = [
          NavigationDestination(
            icon: const Icon(Icons.home_outlined),
            selectedIcon: const Icon(Icons.home),
            label: localizations.homeDestinationLabel,
          ),
          NavigationDestination(
            icon: const Icon(Icons.info_outline),
            selectedIcon: const Icon(Icons.info),
            label: localizations.aboutDestinationLabel,
          ),
        ];
        final wide = constraints.maxWidth >= wideBreakpoint;
        return Scaffold(
          appBar: AppBar(title: Text(localizations.appTitle)),
          body: wide
              ? Row(
                  children: [
                    NavigationRail(
                      key: const Key('wideNavigation'),
                      selectedIndex: navigationShell.currentIndex,
                      onDestinationSelected: _selectDestination,
                      labelType: NavigationRailLabelType.all,
                      destinations: [
                        for (final destination in destinations)
                          NavigationRailDestination(
                            icon: destination.icon,
                            selectedIcon: destination.selectedIcon,
                            label: Text(destination.label),
                          ),
                      ],
                    ),
                    const VerticalDivider(width: 1),
                    Expanded(child: _DestinationViewport(child: navigationShell)),
                  ],
                )
              : _DestinationViewport(child: navigationShell),
          bottomNavigationBar: wide
              ? null
              : NavigationBar(
                  key: const Key('compactNavigation'),
                  selectedIndex: navigationShell.currentIndex,
                  onDestinationSelected: _selectDestination,
                  destinations: destinations,
                ),
        );
      },
    );
  }
}

final class _DestinationViewport extends StatelessWidget {
  const _DestinationViewport({required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) {
    return LayoutBuilder(
      builder: (context, constraints) {
        return Center(
          child: SizedBox(
            key: const Key('destinationViewport'),
            width: math.min(constraints.maxWidth, AppShell.maximumContentWidth),
            height: constraints.maxHeight,
            child: child,
          ),
        );
      },
    );
  }
}
