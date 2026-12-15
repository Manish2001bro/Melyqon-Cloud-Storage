import 'dart:async';
import 'dart:io';

import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';
import 'package:share_plus/share_plus.dart';
import 'package:url_launcher/url_launcher.dart';
import 'package:video_player/video_player.dart';

import '../app_state.dart';

const _vault = 'mvault:';

class Entry {
  Entry(this.name, this.path, this.size, this.isDir);
  final String name, path;
  final int size;
  final bool isDir;
}

class HomeScreen extends StatefulWidget {
  const HomeScreen({super.key, required this.state});
  final AppState state;
  @override
  State<HomeScreen> createState() => _HomeScreenState();
}

class _HomeScreenState extends State<HomeScreen> {
  String cwd = '';
  List<Entry> items = [];
  bool loading = true;
  String? error;
  List<Map<String, dynamic>> transferring = [];
  final List<String> toast = [];
  Timer? _t;

  AppState get s => widget.state;

  @override
  void initState() {
    super.initState();
    _load();
    _t = Timer.periodic(const Duration(seconds: 1), (_) => _stats());
  }

  @override
  void dispose() {
    _t?.cancel();
    super.dispose();
  }

  void _snack(String m) =>
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(m)));

  Future<void> _stats() async {
    try {
      final r = await s.core.rpc('core/stats');
      final t = (r['transferring'] as List? ?? []).cast<Map<String, dynamic>>();
      if (mounted && (t.isNotEmpty || transferring.isNotEmpty)) {
        setState(() => transferring = t);
      }
    } catch (_) {}
  }

  Future<void> _load() async {
    setState(() { loading = true; error = null; });
    try {
      final r = await s.core.rpc('operations/list', {'fs': _vault, 'remote': cwd});
      final list = (r['list'] as List? ?? []).cast<Map<String, dynamic>>();
      items = [
        for (final e in list)
          Entry(e['Name'] as String, e['Path'] as String,
              (e['Size'] as num).toInt(), e['IsDir'] == true)
      ]..sort((a, b) {
          if (a.isDir != b.isDir) return a.isDir ? -1 : 1;
          return a.name.toLowerCase().compareTo(b.name.toLowerCase());
        });
    } catch (e) {
      // A brand-new drive has no folder yet.
      items = [];
      if (!e.toString().contains('not found')) error = e.toString();
    }
    if (mounted) setState(() => loading = false);
  }

  Future<void> _job(String method, Map<String, dynamic> body, String label,
      {void Function()? whenDone}) async {
    final r = await s.core.rpc(method, {...body, '_async': true});
    final id = r['jobid'];
    _snack('$label…');
    while (true) {
      await Future<void>.delayed(const Duration(seconds: 1));
      final st = await s.core.rpc('job/status', {'jobid': id});
      if (st['finished'] == true) {
        if (st['success'] == true) {
          _snack('$label: done');
        } else {
          _snack('$label failed: ${st['error']}');
        }
        whenDone?.call();
        if (mounted) _load();
        return;
      }
    }
  }

  Future<void> _upload() async {
    final res = await FilePicker.platform.pickFiles(allowMultiple: true);
    if (res == null) return;
    for (final f in res.files) {
      final path = f.path;
      if (path == null) continue;
      final isTemp = s.core.isMobile; // picker copies into cache on mobile
      unawaited(_job(
        'operations/copyfile',
        {
          'srcFs': p.dirname(path),
          'srcRemote': p.basename(path),
          'dstFs': _vault,
          'dstRemote': p.posix.join(cwd, p.basename(path)),
        },
        'Uploading ${p.basename(path)}',
        whenDone: () {
          if (isTemp) { try { File(path).deleteSync(); } catch (_) {} } // no local bloat
        },
      ));
    }
  }

  Future<void> _mkdir() async {
    final name = await _ask('New folder', '');
    if (name == null || name.isEmpty) return;
    await s.core.rpc('operations/mkdir', {'fs': _vault, 'remote': p.posix.join(cwd, name)});
    _load();
  }

  Future<String?> _ask(String title, String initial) {
    final c = TextEditingController(text: initial);
    return showDialog<String>(
      context: context,
      builder: (_) => AlertDialog(
        title: Text(title),
        content: TextField(controller: c, autofocus: true),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(context, c.text.trim()), child: const Text('OK')),
        ],
      ),
    );
  }

  Future<void> _rename(Entry e) async {
    final n = await _ask('Rename', e.name);
    if (n == null || n.isEmpty || n == e.name) return;
    final dst = p.posix.join(p.posix.dirname(e.path) == '.' ? '' : p.posix.dirname(e.path), n);
    if (e.isDir) {
      await _job('sync/move', {'srcFs': '$_vault${e.path}', 'dstFs': '$_vault$dst', 'createEmptySrcDirs': true}, 'Renaming');
    } else {
      await _job('operations/movefile', {'srcFs': _vault, 'srcRemote': e.path, 'dstFs': _vault, 'dstRemote': dst}, 'Renaming');
    }
  }

  Future<void> _delete(Entry e) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (_) => AlertDialog(
        title: Text('Delete ${e.name}?'),
        content: const Text('This cannot be undone.'),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(context, true), child: const Text('Delete')),
        ],
      ),
    );
    if (ok != true) return;
    await s.core.rpc(e.isDir ? 'operations/purge' : 'operations/deletefile', {'fs': _vault, 'remote': e.path});
    _load();
  }

  Future<void> _download(Entry e) async {
    final dir = s.core.isMobile
        ? await getApplicationDocumentsDirectory()
        : (await getDownloadsDirectory()) ?? await getApplicationDocumentsDirectory();
    final dest = p.join(dir.path, e.name);
    await _job(
      'operations/copyfile',
      {'srcFs': _vault, 'srcRemote': e.path, 'dstFs': dir.path, 'dstRemote': e.name},
      'Downloading ${e.name}',
      whenDone: () {
        if (s.core.isMobile) {
          Share.shareXFiles([XFile(dest)]);
        }
      },
    );
  }

  Future<void> _open(Entry e) async {
    if (e.isDir) {
      cwd = e.path;
      return _load();
    }
    final ext = p.extension(e.name).toLowerCase();
    final url = s.core.streamUrl(e.path);
    if (const ['.jpg', '.jpeg', '.png', '.gif', '.webp', '.bmp'].contains(ext)) {
      await showDialog<void>(
          context: context,
          builder: (_) => Dialog(child: InteractiveViewer(child: Image.network(url))));
    } else if (const ['.mp4', '.mkv', '.mov', '.webm', '.m4v', '.mp3', '.m4a', '.flac', '.wav', '.ogg'].contains(ext)) {
      if (Platform.isWindows || Platform.isLinux) {
        // Streams over loopback with Range support; no local copy is made.
        await launchUrl(Uri.parse(url), mode: LaunchMode.externalApplication);
      } else {
        await Navigator.push(context, MaterialPageRoute<void>(builder: (_) => _Player(url: url, title: e.name)));
      }
    } else {
      await _download(e);
    }
  }

  void _up() {
    final d = p.posix.dirname(cwd);
    cwd = d == '.' ? '' : d;
    _load();
  }

  String _size(int b) {
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    double v = b.toDouble();
    int i = 0;
    while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
    return '${v.toStringAsFixed(i == 0 ? 0 : 1)} ${u[i]}';
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        leading: cwd.isEmpty ? null : IconButton(icon: const Icon(Icons.arrow_back), onPressed: _up),
        title: Text(cwd.isEmpty ? 'Melyqon Cloud Storage' : p.posix.basename(cwd)),
        actions: [
          IconButton(icon: const Icon(Icons.refresh), onPressed: _load),
          IconButton(icon: const Icon(Icons.settings_outlined), onPressed: () => _settings(context)),
        ],
      ),
      floatingActionButton: Column(mainAxisSize: MainAxisSize.min, children: [
        FloatingActionButton.small(heroTag: 'mk', onPressed: _mkdir, child: const Icon(Icons.create_new_folder_outlined)),
        const SizedBox(height: 10),
        FloatingActionButton.extended(heroTag: 'up', onPressed: _upload, icon: const Icon(Icons.upload), label: const Text('Upload')),
      ]),
      body: Column(children: [
        if (s.notice != null)
          MaterialBanner(content: Text(s.notice!), actions: const [SizedBox()]),
        if (s.mounts.isNotEmpty)
          ListTile(
            dense: true,
            leading: const Icon(Icons.storage),
            title: Text('Mounted as ${s.mounts.first}'),
            trailing: TextButton(onPressed: s.unmount, child: const Text('Eject')),
          ),
        if (transferring.isNotEmpty)
          Column(children: [
            for (final t in transferring.take(3))
              ListTile(
                dense: true,
                title: Text('${t['name']}', maxLines: 1, overflow: TextOverflow.ellipsis),
                subtitle: LinearProgressIndicator(value: ((t['percentage'] ?? 0) as num) / 100),
                trailing: Text('${_size(((t['speed'] ?? 0) as num).toInt())}/s'),
              ),
          ]),
        Expanded(
          child: loading
              ? const Center(child: CircularProgressIndicator())
              : error != null
                  ? Center(child: Text(error!))
                  : items.isEmpty
                      ? const Center(child: Text('Nothing here yet. Tap Upload.'))
                      : RefreshIndicator(
                          onRefresh: _load,
                          child: ListView.builder(
                            itemCount: items.length,
                            itemBuilder: (_, i) {
                              final e = items[i];
                              return ListTile(
                                leading: Icon(e.isDir ? Icons.folder : Icons.insert_drive_file_outlined),
                                title: Text(e.name, maxLines: 1, overflow: TextOverflow.ellipsis),
                                subtitle: e.isDir ? null : Text(_size(e.size)),
                                onTap: () => _open(e),
                                trailing: PopupMenuButton<String>(
                                  onSelected: (v) {
                                    if (v == 'dl') _download(e);
                                    if (v == 'rn') _rename(e);
                                    if (v == 'rm') _delete(e);
                                  },
                                  itemBuilder: (_) => [
                                    if (!e.isDir) const PopupMenuItem(value: 'dl', child: Text('Download')),
                                    const PopupMenuItem(value: 'rn', child: Text('Rename')),
                                    const PopupMenuItem(value: 'rm', child: Text('Delete')),
                                  ],
                                ),
                              );
                            },
                          ),
                        ),
        ),
      ]),
    );
  }

  void _settings(BuildContext context) {
    showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (_) => _Settings(state: s),
    );
  }
}

class _Settings extends StatefulWidget {
  const _Settings({required this.state});
  final AppState state;
  @override
  State<_Settings> createState() => _SettingsState();
}

class _SettingsState extends State<_Settings> {
  AppState get s => widget.state;
  final pw = TextEditingController();
  String? msg;

  @override
  Widget build(BuildContext context) {
    final pr = s.prefs;
    return SafeArea(
      child: Padding(
        padding: EdgeInsets.fromLTRB(20, 20, 20, 20 + MediaQuery.of(context).viewInsets.bottom),
        child: SingleChildScrollView(
          child: Column(mainAxisSize: MainAxisSize.min, crossAxisAlignment: CrossAxisAlignment.start, children: [
            Text('Settings', style: Theme.of(context).textTheme.titleLarge),
            const SizedBox(height: 8),
            if (s.mountSupported) ...[
              SwitchListTile(
                title: const Text('Mount as a drive'),
                subtitle: Text(s.mounts.isEmpty ? 'Appears in your file manager' : 'Mounted at ${s.mounts.first}'),
                value: s.mounts.isNotEmpty,
                onChanged: (v) async {
                  String? err;
                  if (v) {
                    err = await s.mount();
                  } else {
                    await s.unmount();
                  }
                  if (err != null) setState(() => msg = err);
                  setState(() {});
                },
              ),
              SwitchListTile(
                title: const Text('Mount automatically'),
                value: pr.autoMount,
                onChanged: (v) => setState(() => pr.autoMount = v),
              ),
              ListTile(
                title: const Text('Disk cache'),
                subtitle: Text(pr.cacheMode == 'writes'
                    ? 'Minimal: streams reads, uses disk only while saving'
                    : 'Fast: keeps up to ${pr.cacheGb} GB of recent files'),
                trailing: DropdownButton<String>(
                  value: pr.cacheMode,
                  items: const [
                    DropdownMenuItem(value: 'writes', child: Text('Minimal')),
                    DropdownMenuItem(value: 'full', child: Text('Fast')),
                  ],
                  onChanged: (v) => setState(() => pr.cacheMode = v ?? 'writes'),
                ),
              ),
              if (pr.cacheMode == 'full')
                Slider(
                  min: 1, max: 20, divisions: 19, label: '${pr.cacheGb} GB',
                  value: pr.cacheGb.toDouble(),
                  onChanged: (v) => setState(() => pr.cacheGb = v.round()),
                ),
              const Padding(padding: EdgeInsets.only(left: 16), child: Text('Cache changes apply the next time the drive is mounted.', style: TextStyle(fontSize: 12))),
              const Divider(),
            ],
            SwitchListTile(
              title: const Text('Remember on this device'),
              subtitle: const Text('Keeps the unlock key in the OS secure store'),
              value: pr.rememberDevice,
              onChanged: (v) async {
                setState(() => pr.rememberDevice = v);
                if (!v) await s.secure.clearDek();
              },
            ),
            TextField(controller: pw, obscureText: true, decoration: const InputDecoration(labelText: 'New master password')),
            Row(children: [
              TextButton(
                onPressed: () async {
                  final e = await s.changePassword(pw.text);
                  setState(() => msg = e ?? 'Password changed.');
                  if (e == null) pw.clear();
                },
                child: const Text('Change password'),
              ),
              const Spacer(),
              TextButton(onPressed: () { Navigator.pop(context); s.lock(); }, child: const Text('Lock now')),
              TextButton(onPressed: () { Navigator.pop(context); s.logout(); }, child: const Text('Sign out')),
            ]),
            if (msg != null) Text(msg!),
            const SizedBox(height: 6),
            Text('Melyqon Cloud Storage 1.0.0', style: Theme.of(context).textTheme.bodySmall),
          ]),
        ),
      ),
    );
  }
}

class _Player extends StatefulWidget {
  const _Player({required this.url, required this.title});
  final String url, title;
  @override
  State<_Player> createState() => _PlayerState();
}

class _PlayerState extends State<_Player> {
  late final VideoPlayerController c;

  @override
  void initState() {
    super.initState();
    c = VideoPlayerController.networkUrl(Uri.parse(widget.url))
      ..initialize().then((_) { setState(() {}); c.play(); });
  }

  @override
  void dispose() {
    c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: Text(widget.title)),
      backgroundColor: Colors.black,
      body: Center(
        child: c.value.isInitialized
            ? GestureDetector(
                onTap: () => setState(() => c.value.isPlaying ? c.pause() : c.play()),
                child: AspectRatio(aspectRatio: c.value.aspectRatio, child: VideoPlayer(c)))
            : const CircularProgressIndicator(),
      ),
      bottomNavigationBar: c.value.isInitialized ? VideoProgressIndicator(c, allowScrubbing: true) : null,
    );
  }
}
