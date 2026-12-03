import 'package:flutter/widgets.dart';
import 'package:go_router/go_router.dart';

import '../about/about_page.dart';
import '../home/home_page.dart';
import 'app_shell.dart';
import 'unknown_location_page.dart';

enum AppRoute { home, about }

abstract final class AppRoutePath {
  static const String home = '/';
  static const String about = '/about';
}

GoRouter createAppRouter({String initialLocation = AppRoutePath.home}) {
  return GoRouter(
    initialLocation: initialLocation,
    restorationScopeId: 'application-router',
    routes: [
      StatefulShellRoute(
        restorationScopeId: 'destination-shell',
        navigatorContainerBuilder: _buildNavigatorContainer,
        builder: (context, state, navigationShell) {
          return AppShell(navigationShell: navigationShell);
        },
        branches: [
          StatefulShellBranch(
            restorationScopeId: 'home-branch',
            routes: [
              GoRoute(
                path: AppRoutePath.home,
                name: AppRoute.home.name,
                pageBuilder: (context, state) {
                  return NoTransitionPage<void>(
                    key: state.pageKey,
                    restorationId: 'home-route',
                    child: const HomePage(),
                  );
                },
              ),
            ],
          ),
          StatefulShellBranch(
            restorationScopeId: 'about-branch',
            routes: [
              GoRoute(
                path: AppRoutePath.about,
                name: AppRoute.about.name,
                pageBuilder: (context, state) {
                  return NoTransitionPage<void>(
                    key: state.pageKey,
                    restorationId: 'about-route',
                    child: const AboutPage(),
                  );
                },
              ),
            ],
          ),
        ],
      ),
    ],
    errorBuilder: (context, state) {
      return UnknownLocationPage(location: state.uri.toString());
    },
  );
}

Widget _buildNavigatorContainer(
  BuildContext _,
  StatefulNavigationShell navigationShell,
  List<Widget> children,
) {
  return _DestinationNavigatorContainer(
    currentIndex: navigationShell.currentIndex,
    children: children,
  );
}

final class _DestinationNavigatorContainer extends StatefulWidget {
  const _DestinationNavigatorContainer({required this.currentIndex, required this.children});

  final int currentIndex;
  final List<Widget> children;

  @override
  State<_DestinationNavigatorContainer> createState() => _DestinationNavigatorContainerState();
}

final class _DestinationNavigatorContainerState extends State<_DestinationNavigatorContainer> {
  late final List<FocusScopeNode> _focusScopes;
  var _focusRequestGeneration = 0;

  @override
  void initState() {
    super.initState();
    _focusScopes = [
      for (var index = 0; index < widget.children.length; index++)
        FocusScopeNode(
          debugLabel: 'destinationBranch$index',
          canRequestFocus: index == widget.currentIndex,
        ),
    ];
  }

  @override
  void didUpdateWidget(_DestinationNavigatorContainer oldWidget) {
    super.didUpdateWidget(oldWidget);
    assert(widget.children.length == _focusScopes.length);
    if (oldWidget.currentIndex == widget.currentIndex) {
      return;
    }
    _focusScopes[oldWidget.currentIndex].canRequestFocus = false;
    final currentIndex = widget.currentIndex;
    final activeScope = _focusScopes[currentIndex]..canRequestFocus = true;
    final requestGeneration = ++_focusRequestGeneration;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted ||
          requestGeneration != _focusRequestGeneration ||
          widget.currentIndex != currentIndex) {
        return;
      }
      if (activeScope.focusedChild == null) {
        activeScope.nextFocus();
      } else {
        activeScope.requestFocus();
      }
    });
  }

  @override
  void dispose() {
    for (final focusScope in _focusScopes) {
      focusScope.dispose();
    }
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return IndexedStack(
      index: widget.currentIndex,
      children: [
        for (var index = 0; index < widget.children.length; index++)
          Offstage(
            offstage: index != widget.currentIndex,
            child: TickerMode(
              enabled: index == widget.currentIndex,
              child: FocusScope.withExternalFocusNode(
                focusScopeNode: _focusScopes[index],
                child: widget.children[index],
              ),
            ),
          ),
      ],
    );
  }
}
