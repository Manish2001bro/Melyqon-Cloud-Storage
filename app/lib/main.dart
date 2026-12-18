import 'dart:io';
import 'dart:ui' show AppExitResponse;

import 'package:flutter/material.dart';

import 'app_state.dart';
import 'screens/home.dart';
import 'screens/login.dart';
import 'screens/vault.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(const MelyqonApp());
}

const brand = Color(0xFF5B3DF5);
const brandTeal = Color(0xFF14B8A6);

class MelyqonApp extends StatefulWidget {
  const MelyqonApp({super.key});
  @override
  State<MelyqonApp> createState() => _MelyqonAppState();
}

class _MelyqonAppState extends State<MelyqonApp> with WidgetsBindingObserver {
  final state = AppState();

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    state.boot();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState lifecycle) {
    if (lifecycle == AppLifecycleState.resumed) state.onResume();
    if (lifecycle == AppLifecycleState.paused || lifecycle == AppLifecycleState.hidden) state.onPause();
  }

  @override
  Future<AppExitResponse> didRequestAppExit() async {
    await state.shutdown(); // unmounts the drive and stops the engine
    return AppExitResponse.exit;
  }

  ThemeData _theme(Brightness b) => ThemeData(
        useMaterial3: true,
        colorScheme: ColorScheme.fromSeed(
            seedColor: brand, secondary: brandTeal, brightness: b),
        visualDensity: VisualDensity.adaptivePlatformDensity,
      );

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'Melyqon Cloud Storage',
      debugShowCheckedModeBanner: false,
      theme: _theme(Brightness.light),
      darkTheme: _theme(Brightness.dark),
      home: ListenableBuilder(
        listenable: state,
        builder: (context, _) {
          switch (state.phase) {
            case Phase.booting:
              return Scaffold(
                body: Center(
                  child: Column(mainAxisSize: MainAxisSize.min, children: [
                    const CircularProgressIndicator(),
                    const SizedBox(height: 18),
                    Text(state.status),
                  ]),
                ),
              );
            case Phase.offline:
              return Scaffold(
                body: Center(
                  child: Padding(
                    padding: const EdgeInsets.all(32),
                    child: Column(mainAxisSize: MainAxisSize.min, children: [
                      const Icon(Icons.cloud_off, size: 48),
                      const SizedBox(height: 14),
                      const Text('TeraBox is slow or unreachable', style: TextStyle(fontSize: 18)),
                      const SizedBox(height: 8),
                      const Text(
                        'You are still signed in. Melyqon keeps trying by itself.',
                        textAlign: TextAlign.center,
                      ),
                      const SizedBox(height: 18),
                      FilledButton(onPressed: state.retryNow, child: const Text('Try now')),
                    ]),
                  ),
                ),
              );
            case Phase.needLogin:
              return LoginScreen(state: state);
            case Phase.needVaultSetup:
              return VaultSetupScreen(state: state);
            case Phase.needUnlock:
              return UnlockScreen(state: state);
            case Phase.ready:
              return HomeScreen(state: state);
            case Phase.fatal:
              return Scaffold(
                body: Center(
                  child: Padding(
                    padding: const EdgeInsets.all(32),
                    child: Column(mainAxisSize: MainAxisSize.min, children: [
                      const Icon(Icons.error_outline, size: 48),
                      const SizedBox(height: 12),
                      Text(state.message ?? 'Something went wrong.',
                          textAlign: TextAlign.center),
                      const SizedBox(height: 16),
                      FilledButton(
                          onPressed: () => exit(0), child: const Text('Close')),
                    ]),
                  ),
                ),
              );
          }
        },
      ),
    );
  }
}
