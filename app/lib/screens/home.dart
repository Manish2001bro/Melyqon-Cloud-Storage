import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';
import 'package:url_launcher/url_launcher.dart';
import 'package:video_player/video_player.dart';

import '../app_state.dart';
import '../downloader.dart';
import '../library.dart';
import '../native_picker.dart';
import '../thumbnailer.dart';

const _vault = 'mvault:';

class Entry {
  Entry(this.name, this.path, this.size, this.isDir);
  final String name, path;
  final int size;
  final bool isDir;
}

class _Src {
  _Src({this.path, this.uri, required this.name, this.mime, this.temp = false});
  final String? path, uri, mime;
  final String name;
  final bool temp; // a picker cache copy that we delete afterwards
}

class _UpItem {
  _UpItem(this.id, this.name, {this.path, this.uri, this.mime, this.temp = false});
  final String id, name;
  final String? path, uri, mime;
  final bool temp;
  int done = 0, read = 0, size = 0;
  String state = 'queued';
  String? error;
  double speed = 0; // bytes per second, smoothed
  int _lastDone = 0, _lastMs = 0;
  // every byte has been handed over; TeraBox is still confirming the file
  bool get finalizing => state == 'running' && size > 0 && read >= size;
}

class _DlItem {
  _DlItem(this.name);
  final String name;
  int done = 0, total = 0;
}

enum _DupChoice { skip, anyway, cancel }

class HomeScreen extends StatefulWidget {
  const HomeScreen({super.key, required this.state});
  final AppState state;
  @override
  State<HomeScreen> createState() => _HomeScreenState();
}

class _HomeScreenState extends State<HomeScreen> with SingleTickerProviderStateMixin {
  static const _tabNames = ['All', 'Photos', 'Videos', 'Documents', 'Audio'];

  String cwd = '';
  List<Entry> items = [];
  bool loading = true;
  String? error;
  bool searching = false;
  final q = TextEditingController();
  late final Library lib;
  late final TabController tabs;
  final Map<String, _UpItem> ups = {};
  final Map<String, _DlItem> dls = {};
  // Upload/download progress changes many times a second. It repaints only
  // the two progress cards, never the (possibly huge) grid or list below.
  final ValueNotifier<int> tick = ValueNotifier<int>(0);
  int _thumbWork = 0; // thumbnails being generated right now
  Timer? _poll;
  int _epoch = 0;

  AppState get s => widget.state;

  @override
  void initState() {
    super.initState();
    lib = Library(s.core);
    tabs = TabController(length: _tabNames.length, vsync: this)
      ..addListener(() {
        if (!tabs.indexIsChanging) setState(() {});
      });
    _epoch = s.sessionEpoch;
    s.addListener(_onApp);
    _load();
    lib.refresh();
  }

  @override
  void dispose() {
    s.removeListener(_onApp);
    _poll?.cancel();
    tabs.dispose();
    tick.dispose();
    q.dispose();
    lib.dispose();
    super.dispose();
  }

  // A silent session refresh happened: reload quietly, no prompt.
  void _onApp() {
    if (s.sessionEpoch != _epoch) {
      _epoch = s.sessionEpoch;
      _load();
      lib.refresh(force: true);
    }
  }

  void _snack(String m) {
    if (!mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(m)));
  }

  // ---- folder browser --------------------------------------------------------

  Future<void> _load() async {
    // 1) Instant: show the folder straight from the in-memory index.
    final hadIndex = lib.loaded;
    if (hadIndex) {
      final v = lib.folderView(cwd);
      items = [
        for (final f in v.folders)
          if (!(cwd.isEmpty && f.startsWith('.melyqon'))) Entry(f, p.posix.join(cwd, f), 0, true),
        for (final f in v.files) Entry(f.name, f.path, f.size, false),
      ];
      error = null;
      loading = false;
    } else {
      loading = true;
      error = null;
    }
    if (mounted) setState(() {});

    // 2) Truth: the real listing (also shows empty folders). On failure the
    //    instant view stays rather than turning into an error page.
    try {
      final r = await s.core.rpc('operations/list', {'fs': _vault, 'remote': cwd});
      final list = (r['list'] as List? ?? []).cast<Map<String, dynamic>>();
      items = [
        for (final e in list)
          if (!(cwd.isEmpty && (e['Name'] as String).startsWith('.melyqon')))
            Entry(e['Name'] as String, e['Path'] as String, (e['Size'] as num).toInt(), e['IsDir'] == true)
      ]..sort((a, b) {
          if (a.isDir != b.isDir) return a.isDir ? -1 : 1;
          return a.name.toLowerCase().compareTo(b.name.toLowerCase());
        });
      error = null;
    } catch (e) {
      if (!hadIndex) {
        items = [];
        if (!e.toString().contains('not found')) error = e.toString();
      }
      s.sessionCheck(); // start silent recovery right away if the session died
    }
    if (mounted) setState(() => loading = false);
  }

  Future<void> _reloadAll() async {
    await _load();
    await lib.refresh(force: true);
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
        _snack(st['success'] == true ? '$label: done' : '$label failed: ${st['error']}');
        whenDone?.call();
        if (mounted) _reloadAll();
        return;
      }
    }
  }

  // ---- upload with pre-flight duplicate check --------------------------------

  void _chooseUpload() {
    if (!NativePicker.supported) {
      _upload();
      return;
    }
    showModalBottomSheet<void>(
      context: context,
      builder: (_) => SafeArea(
        child: Column(mainAxisSize: MainAxisSize.min, children: [
          ListTile(
            leading: const Icon(Icons.photo_library_outlined),
            title: const Text('Photos & videos'),
            onTap: () { Navigator.pop(context); _upload(media: true); },
          ),
          ListTile(
            leading: const Icon(Icons.insert_drive_file_outlined),
            title: const Text('Files'),
            onTap: () { Navigator.pop(context); _upload(); },
          ),
        ]),
      ),
    );
  }

  Future<void> _upload({bool media = false}) async {
    final srcs = <_Src>[];
    if (NativePicker.supported) {
      // Android: no copy. The engine reads each file straight from its source.
      try {
        final picked = await NativePicker.pick(mimeTypes: media ? const ['image/*', 'video/*'] : null);
        for (final it in picked) {
          srcs.add(_Src(uri: it.uri, name: it.name, mime: it.mime));
        }
      } catch (e) {
        _snack('Could not open the picker: $e');
        return;
      }
    } else {
      final res = await FilePicker.platform.pickFiles(allowMultiple: true);
      if (res == null) return;
      for (final f in res.files) {
        if (f.path != null) srcs.add(_Src(path: f.path, name: f.name, temp: s.core.isMobile));
      }
    }
    if (srcs.isEmpty) return;
    _snack('Checking ${srcs.length} file${srcs.length == 1 ? '' : 's'}…');

    final req = <Map<String, dynamic>>[];
    for (final x in srcs) {
      final dst = p.posix.join(cwd, x.name);
      if (x.uri != null) {
        var fd = 0; // 0 = the engine reports this one file as unreadable
        try {
          fd = await NativePicker.openFd(x.uri!);
        } catch (_) {}
        req.add({'fd': fd, 'name': x.name, 'dst': dst});
      } else {
        req.add({'src': x.path, 'name': x.name, 'dst': dst});
      }
    }
    Map<String, dynamic> chk;
    try {
      chk = await s.core.rpc('melyqon/upload/check', {'files': req}, const Duration(minutes: 15));
    } catch (e) {
      _snack('Could not check files: $e');
      s.log('upload check failed: $e');
      _cleanPickerCache();
      s.sessionCheck();
      return;
    }
    if (chk['ok'] != true) {
      _snack(chk['message'] as String? ?? 'Could not check files.');
      return;
    }
    final results = (chk['results'] as List).cast<Map<String, dynamic>>();
    _Src srcOf(Map<String, dynamic> r) => srcs[(r['i'] as num).toInt()];
    void dropTemp(Iterable<Map<String, dynamic>> rs) {
      for (final r in rs) {
        final x = srcOf(r);
        if (x.temp && x.path != null) _rm(x.path!);
      }
    }

    final broken = results.where((r) => r['status'] == 'error').toList();
    final dups = results.where((r) => r['status'] == 'exists' || r['status'] == 'duplicate').toList();

    var choice = _DupChoice.skip;
    if (dups.isNotEmpty) {
      choice = await _askDuplicates(dups, results.length);
      if (choice == _DupChoice.cancel) {
        dropTemp(results);
        return;
      }
    }
    final go = results.where((r) =>
        r['status'] == 'new' ||
        (choice == _DupChoice.anyway && (r['status'] == 'exists' || r['status'] == 'duplicate'))).toList();
    dropTemp(results.where((r) => !go.contains(r)));
    if (broken.isNotEmpty) {
      _snack('${broken.length} file${broken.length == 1 ? '' : 's'} could not be read and were skipped.');
    }
    if (go.isEmpty) {
      _cleanPickerCache();
      if (broken.isEmpty) {
        _snack(dups.length == results.length
            ? 'Already uploaded. Nothing was sent, so no data used.'
            : 'Nothing to upload.');
      }
      return;
    }
    final skippedDup = dups.length - (choice == _DupChoice.anyway ? dups.length : 0);
    if (skippedDup > 0) _snack('$skippedDup already uploaded, skipped. Uploading ${go.length}.');

    for (final r in go) {
      final x = srcOf(r);
      try {
        final body = <String, dynamic>{'dst': r['dst'], 'name': x.name};
        if (x.uri != null) {
          body['fd'] = await NativePicker.openFd(x.uri!);
        } else {
          body['src'] = x.path;
        }
        final st = await s.core.rpc('melyqon/upload/start', body);
        if (st['ok'] == true) {
          final id = st['id'] as String;
          ups[id] = _UpItem(id, x.name, path: x.path, uri: x.uri, mime: x.mime, temp: x.temp)
            ..size = ((r['size'] ?? 0) as num).toInt();
        } else {
          _snack('${x.name}: ${st['message'] ?? 'could not start'}');
        }
      } catch (e) {
        s.log('upload start failed: $e');
        _snack('Upload failed to start: $e');
      }
    }
    tick.value++;
    _startPolling();
  }

  // Android keeps a backgrounded app alive only with a foreground service.
  void _syncKeepAlive() {
    final busy = ups.isNotEmpty || dls.isNotEmpty;
    NativePicker.keepAlive(busy,
        text: ups.isNotEmpty
            ? 'Uploading ${ups.length} file${ups.length == 1 ? '' : 's'}'
            : 'Downloading ${dls.length} file${dls.length == 1 ? '' : 's'}');
  }

  // file_picker keeps a full copy of every picked file in the app cache.
  void _cleanPickerCache() {
    if (!s.core.isMobile) return;
    FilePicker.platform.clearTemporaryFiles().catchError((_) => null);
  }

  void _rm(String path) {
    try {
      File(path).deleteSync();
    } catch (_) {}
  }

  Future<_DupChoice> _askDuplicates(List<Map<String, dynamic>> dups, int total) async {
    final r = await showDialog<_DupChoice>(
      context: context,
      builder: (_) => AlertDialog(
        title: Text(dups.length == total ? 'Already uploaded' : 'Some files are already uploaded'),
        content: SizedBox(
          width: double.maxFinite,
          child: ListView(shrinkWrap: true, children: [
            Text(dups.length == total
                ? 'These files are already in your drive. Skipping saves your mobile data.'
                : '${dups.length} of $total files are already in your drive. Skipping saves your mobile data.'),
            const SizedBox(height: 12),
            for (final d in dups.take(8))
              ListTile(
                dense: true,
                contentPadding: EdgeInsets.zero,
                leading: const Icon(Icons.check_circle_outline),
                title: Text('${d['name'] ?? ''}', maxLines: 1, overflow: TextOverflow.ellipsis),
                subtitle: Text(d['status'] == 'exists' ? 'Same file is already here' : 'Already stored as ${d['existing']}',
                    maxLines: 1, overflow: TextOverflow.ellipsis),
              ),
            if (dups.length > 8) Text('…and ${dups.length - 8} more'),
          ]),
        ),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context, _DupChoice.cancel), child: const Text('Cancel')),
          TextButton(onPressed: () => Navigator.pop(context, _DupChoice.anyway), child: const Text('Upload anyway')),
          FilledButton(onPressed: () => Navigator.pop(context, _DupChoice.skip), child: const Text('Skip duplicates')),
        ],
      ),
    );
    return r ?? _DupChoice.cancel;
  }

  void _startPolling() {
    _poll ??= Timer.periodic(const Duration(milliseconds: 700), (_) => _pollUploads());
    _syncKeepAlive();
  }

  bool _polling = false;

  Future<void> _pollUploads() async {
    if (_polling || ups.isEmpty) return;
    _polling = true;
    try {
      final r = await s.core.rpc('melyqon/upload/status', null, const Duration(seconds: 15));
      final jobs = (r['jobs'] as List? ?? []).cast<Map<String, dynamic>>();
      final seen = <String>{};
      final finished = <String>[];
      final nowMs = DateTime.now().millisecondsSinceEpoch;
      for (final j in jobs) {
        final id = j['id'] as String;
        final u = ups[id];
        if (u == null) continue;
        seen.add(id);
        final d = ((j['done'] ?? 0) as num).toInt();
        if (u._lastMs != 0 && nowMs > u._lastMs) {
          final inst = (d - u._lastDone) * 1000 / (nowMs - u._lastMs);
          u.speed = u.speed == 0 ? inst : u.speed * 0.7 + inst * 0.3;
        }
        u._lastDone = d;
        u._lastMs = nowMs;
        u.done = d;
        u.read = ((j['read'] ?? 0) as num).toInt();
        u.state = j['state'] as String? ?? u.state;
        u.error = j['error'] as String?;
        if (u.state == 'done' || u.state == 'failed' || u.state == 'canceled') {
          finished.add(id);
          if (u.state == 'failed') _snack('${u.name}: ${u.error ?? 'upload failed'}');
          // Thumbnail first (it may need the original), then clean up.
          // Runs beside the poll loop so progress of other files never stalls.
          unawaited(_finishItem(u, u.state == 'done' ? j['hash'] as String? : null));
        }
      }
      // A job the engine no longer knows can never finish: drop it, do not
      // leave a "100%" card on screen forever.
      for (final id in ups.keys.toList()) {
        if (!seen.contains(id) && !finished.contains(id)) {
          s.log('upload $id vanished from the engine; removing it');
          finished.add(id);
          final u = ups[id]!;
          if (u.temp && u.path != null) _rm(u.path!);
        }
      }
      for (final id in finished) { ups.remove(id); }
      if (ups.isEmpty) {
        _poll?.cancel();
        _poll = null;
        if (finished.isNotEmpty) _reloadAll();
      }
      _syncKeepAlive();
      tick.value++;
    } catch (e) {
      s.log('upload poll error: $e');
      s.sessionCheck();
    } finally {
      _polling = false;
    }
  }

  // Encrypted ~15 KB preview, made on this device while the original is here.
  Future<void> _finishItem(_UpItem u, String? hash) async {
    try {
      if (hash != null && hash.length >= 32) {
        // at most two thumbnails at a time: keeps RAM and the UI thread calm
        while (_thumbWork >= 2) {
          await Future<void>.delayed(const Duration(milliseconds: 120));
        }
        _thumbWork++;
        try {
          final bytes = u.uri != null
              ? await NativePicker.thumb(u.uri!, u.mime ?? '')
              : (u.path != null ? await Thumbnailer.make(u.path!) : null);
          if (bytes != null) {
            await s.core.rpc('melyqon/thumb/put', {'id': hash.substring(0, 32), 'data': base64Encode(bytes)});
          }
        } finally {
          _thumbWork--;
        }
      }
    } catch (e) {
      s.log('thumbnail skipped: $e'); // a missing preview is never fatal
    } finally {
      if (u.temp && u.path != null) _rm(u.path!);
      if (ups.isEmpty && _thumbWork == 0) {
        _cleanPickerCache();
        lib.refresh(); // pick up the freshly stored previews (cheap: cached listing)
      }
    }
  }

  // ---- file actions ----------------------------------------------------------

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

  Future<void> _rename(String path, bool isDir) async {
    final n = await _ask('Rename', p.posix.basename(path));
    if (n == null || n.isEmpty || n == p.posix.basename(path)) return;
    final parent = p.posix.dirname(path) == '.' ? '' : p.posix.dirname(path);
    final dst = p.posix.join(parent, n);
    if (isDir) {
      await _job('sync/move', {'srcFs': '$_vault$path', 'dstFs': '$_vault$dst', 'createEmptySrcDirs': true}, 'Renaming');
    } else {
      await _job('operations/movefile', {'srcFs': _vault, 'srcRemote': path, 'dstFs': _vault, 'dstRemote': dst}, 'Renaming');
    }
    await s.core.rpc('melyqon/catalog/move', {'from': path, 'to': dst});
  }

  Future<void> _delete(String path, bool isDir) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (_) => AlertDialog(
        title: Text('Delete ${p.posix.basename(path)}?'),
        content: const Text('This cannot be undone.'),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(context, true), child: const Text('Delete')),
        ],
      ),
    );
    if (ok != true) return;
    await s.core.rpc(isDir ? 'operations/purge' : 'operations/deletefile', {'fs': _vault, 'remote': path});
    await s.core.rpc('melyqon/catalog/forget', {'path': path});
    _reloadAll();
  }

  Future<void> _download(String path) async {
    final name = p.posix.basename(path);
    if (Downloader.supported) return _downloadAndroid(path, name);
    // Desktop: the Downloads folder. iPhone: the app's Documents folder, which
    // appears in Files > On My iPhone > Melyqon Cloud Storage.
    final dir = s.core.isMobile
        ? await getApplicationDocumentsDirectory()
        : (await getDownloadsDirectory()) ?? await getApplicationDocumentsDirectory();
    final id = DateTime.now().microsecondsSinceEpoch.toString();
    final item = _DlItem(name);
    dls[id] = item;
    tick.value++;
    try {
      final saved = await Downloader.saveToFile(
        url: s.core.streamUrl(path, download: true),
        destDir: dir.path,
        name: name,
        onProgress: (d, t) {
          item.done = d;
          item.total = t;
          tick.value++;
        },
      );
      _snack(Platform.isIOS ? 'Saved in Files > On My iPhone > Melyqon Cloud Storage' : 'Saved to $saved');
    } catch (e) {
      _snack('Download failed: $e');
      s.sessionCheck();
    } finally {
      dls.remove(id);
      tick.value++;
    }
  }

  // Android: stream the decrypted file straight into the phone's public
  // Downloads/Melyqon folder. No copy is kept inside the app's own storage.
  Future<void> _downloadAndroid(String path, String name) async {
    final id = DateTime.now().microsecondsSinceEpoch.toString();
    final item = _DlItem(name);
    dls[id] = item;
    tick.value++;
    _syncKeepAlive();
    try {
      final uri = await Downloader.saveToDownloads(
        id: id,
        url: s.core.streamUrl(path, download: true),
        name: name,
        onProgress: (d, t) {
          item.done = d;
          item.total = t;
          tick.value++;
        },
      );
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
        content: Text('Saved to Downloads/Melyqon/$name'),
        action: SnackBarAction(label: 'Open', onPressed: () => Downloader.open(uri, name)),
      ));
    } catch (e) {
      _snack('Download failed: $e');
      s.sessionCheck();
    } finally {
      dls.remove(id);
      tick.value++;
      _syncKeepAlive();
    }
  }

  Future<void> _openFile(String path) async {
    final name = p.posix.basename(path);
    final ext = p.extension(name).toLowerCase();
    final url = s.core.streamUrl(path);
    if (const ['.jpg', '.jpeg', '.png', '.gif', '.webp', '.bmp'].contains(ext)) {
      await showDialog<void>(
          context: context,
          builder: (_) => Dialog(child: InteractiveViewer(child: Image.network(url))));
    } else if (const ['.mp4', '.mkv', '.mov', '.webm', '.m4v', '.mp3', '.m4a', '.flac', '.wav', '.ogg'].contains(ext)) {
      if (Platform.isWindows || Platform.isLinux) {
        await launchUrl(Uri.parse(url), mode: LaunchMode.externalApplication);
      } else {
        await Navigator.push(context, MaterialPageRoute<void>(builder: (_) => _Player(url: url, title: name)));
      }
    } else {
      await _download(path);
    }
  }

  void _openEntry(Entry e) {
    if (e.isDir) {
      cwd = e.path;
      _load();
    } else {
      _openFile(e.path);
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

  IconData _icon(int cat) {
    switch (cat) {
      case Cat.photo: return Icons.image_outlined;
      case Cat.video: return Icons.movie_outlined;
      case Cat.audio: return Icons.audiotrack_outlined;
      case Cat.doc: return Icons.description_outlined;
      default: return Icons.insert_drive_file_outlined;
    }
  }

  // ---- build -----------------------------------------------------------------

  bool get _folderMode => tabs.index == 0 && q.text.trim().isEmpty;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        leading: _folderMode && cwd.isNotEmpty
            ? IconButton(icon: const Icon(Icons.arrow_back), onPressed: _up)
            : null,
        title: searching
            ? TextField(
                controller: q,
                autofocus: true,
                decoration: const InputDecoration(hintText: 'Search all files', border: InputBorder.none),
                onChanged: (_) => setState(() {}),
              )
            : Text(_folderMode && cwd.isNotEmpty ? p.posix.basename(cwd) : 'Melyqon Cloud Storage'),
        actions: [
          IconButton(
            icon: Icon(searching ? Icons.close : Icons.search),
            onPressed: () => setState(() {
              searching = !searching;
              if (!searching) q.clear();
            }),
          ),
          IconButton(icon: const Icon(Icons.refresh), onPressed: _reloadAll),
          IconButton(icon: const Icon(Icons.settings_outlined), onPressed: () => _settings(context)),
        ],
        bottom: TabBar(
          controller: tabs,
          isScrollable: true,
          tabAlignment: TabAlignment.start,
          tabs: [for (final t in _tabNames) Tab(text: t)],
        ),
      ),
      floatingActionButton: Column(mainAxisSize: MainAxisSize.min, children: [
        if (_folderMode)
          FloatingActionButton.small(heroTag: 'mk', onPressed: _mkdir, child: const Icon(Icons.create_new_folder_outlined)),
        const SizedBox(height: 10),
        FloatingActionButton.extended(heroTag: 'up', onPressed: _chooseUpload, icon: const Icon(Icons.upload), label: const Text('Upload')),
      ]),
      body: Column(children: [
        if (s.notice != null) MaterialBanner(content: Text(s.notice!), actions: const [SizedBox()]),
        if (s.mounts.isNotEmpty)
          ListTile(
            dense: true,
            leading: const Icon(Icons.storage),
            title: Text('Mounted as ${s.mounts.first}'),
            trailing: TextButton(onPressed: s.unmount, child: const Text('Eject')),
          ),
        ValueListenableBuilder<int>(
          valueListenable: tick,
          builder: (_, __, ___) => Column(children: [
            if (ups.isNotEmpty) _uploadPanel(),
            if (dls.isNotEmpty) _downloadPanel(),
          ]),
        ),
        Expanded(child: _folderMode ? _folderList() : _libraryView()),
      ]),
    );
  }

  Widget _uploadPanel() {
    final list = ups.values.toList();
    final total = list.fold<int>(0, (a, u) => a + u.size);
    final done = list.fold<int>(0, (a, u) => a + u.done);
    final speed = list.fold<double>(0, (a, u) => a + (u.state == 'running' ? u.speed : 0));
    final left = speed > 1024 ? ((total - done) / speed).round() : -1;
    final allFinalizing = list.isNotEmpty && list.every((u) => u.finalizing);
    String eta(int sec) => sec < 90 ? '${sec}s' : (sec < 5400 ? '${(sec / 60).round()} min' : '${(sec / 3600).toStringAsFixed(1)} h');
    return Card(
      margin: const EdgeInsets.fromLTRB(12, 8, 12, 4),
      child: Padding(
        padding: const EdgeInsets.all(12),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          Text(
            allFinalizing
                ? 'Finishing ${list.length} upload${list.length == 1 ? '' : 's'}…'
                : 'Uploading ${list.length} file${list.length == 1 ? '' : 's'}  ·  ${_size(done)} of ${_size(total)}'
                    '${speed > 1024 ? '  ·  ${_size(speed.round())}/s' : ''}${left >= 0 ? '  ·  ${eta(left)} left' : ''}',
          ),
          const SizedBox(height: 6),
          LinearProgressIndicator(value: (total == 0 || allFinalizing) ? null : done / total),
          for (final u in list.take(3))
            ListTile(
              dense: true,
              contentPadding: EdgeInsets.zero,
              title: Text(u.name, maxLines: 1, overflow: TextOverflow.ellipsis),
              subtitle: Text(u.state == 'queued'
                  ? 'Waiting…'
                  : (u.finalizing
                      ? 'Finishing… TeraBox is confirming the file'
                      : '${u.size == 0 ? 0 : (u.done * 100 ~/ u.size)}%')),
              trailing: IconButton(
                tooltip: 'Cancel',
                icon: const Icon(Icons.close),
                onPressed: () => s.core.rpc('melyqon/upload/cancel', {'id': u.id}),
              ),
            ),
          if (list.length > 3) Text('+ ${list.length - 3} more'),
        ]),
      ),
    );
  }

  Widget _downloadPanel() {
    return Card(
      margin: const EdgeInsets.fromLTRB(12, 8, 12, 4),
      child: Padding(
        padding: const EdgeInsets.all(12),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          for (final d in dls.values) ...[
            Text('Downloading ${d.name}  ·  ${d.total > 0 ? '${_size(d.done)} of ${_size(d.total)}' : _size(d.done)}',
                maxLines: 1, overflow: TextOverflow.ellipsis),
            const SizedBox(height: 6),
            LinearProgressIndicator(value: d.total > 0 ? d.done / d.total : null),
          ],
        ]),
      ),
    );
  }

  Widget _folderList() {
    if (loading) return const Center(child: CircularProgressIndicator());
    if (error != null) return Center(child: Text(error!));
    if (items.isEmpty) return const Center(child: Text('Nothing here yet. Tap Upload.'));
    return RefreshIndicator(
      onRefresh: _reloadAll,
      child: ListView.builder(
        itemCount: items.length,
        itemBuilder: (_, i) {
          final e = items[i];
          return ListTile(
            leading: Icon(e.isDir ? Icons.folder : _icon(categoryOfName(e.name))),
            title: Text(e.name, maxLines: 1, overflow: TextOverflow.ellipsis),
            subtitle: e.isDir ? null : Text(_size(e.size)),
            onTap: () => _openEntry(e),
            trailing: PopupMenuButton<String>(
              onSelected: (v) {
                if (v == 'dl') _download(e.path);
                if (v == 'rn') _rename(e.path, e.isDir);
                if (v == 'rm') _delete(e.path, e.isDir);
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
    );
  }

  Widget _libraryView() {
    return ListenableBuilder(
      listenable: lib,
      builder: (context, _) {
        if (lib.loading && !lib.loaded) return const Center(child: CircularProgressIndicator());
        if (lib.error != null && !lib.loaded) {
          return Center(child: Text(lib.error!));
        }
        final cat = tabs.index == 0 ? null : tabs.index;
        final list = lib.by(cat, q.text);
        if (list.isEmpty) {
          return Center(child: Text(q.text.trim().isEmpty ? 'No ${_tabNames[tabs.index].toLowerCase()} yet.' : 'No matches.'));
        }
        final media = tabs.index == 1 || tabs.index == 2;
        return RefreshIndicator(
          onRefresh: () => lib.refresh(force: true),
          child: media ? _grid(list) : _flatList(list),
        );
      },
    );
  }

  static const _months = ['January', 'February', 'March', 'April', 'May', 'June', 'July',
    'August', 'September', 'October', 'November', 'December'];

  // Photos and videos grouped by month, newest first, like a camera roll.
  Widget _grid(List<LibItem> list) {
    final sections = <(String, List<LibItem>)>[];
    String? cur;
    for (final it in list) {
      final d = DateTime.fromMillisecondsSinceEpoch(it.time * 1000);
      final key = '${_months[d.month - 1]} ${d.year}';
      if (key != cur) {
        sections.add((key, <LibItem>[]));
        cur = key;
      }
      sections.last.$2.add(it);
    }
    return CustomScrollView(
      cacheExtent: 800,
      physics: const AlwaysScrollableScrollPhysics(),
      slivers: [
        for (final sec in sections) ...[
          SliverToBoxAdapter(
            child: Padding(
              padding: const EdgeInsets.fromLTRB(12, 14, 12, 6),
              child: Text(sec.$1, style: Theme.of(context).textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w600)),
            ),
          ),
          SliverPadding(
            padding: const EdgeInsets.symmetric(horizontal: 4),
            sliver: SliverGrid(
              gridDelegate: const SliverGridDelegateWithMaxCrossAxisExtent(
                maxCrossAxisExtent: 140,
                mainAxisSpacing: 4,
                crossAxisSpacing: 4,
              ),
              delegate: SliverChildBuilderDelegate(
                (_, i) => _gridTile(sec.$2[i]),
                childCount: sec.$2.length,
                addAutomaticKeepAlives: false,
              ),
            ),
          ),
        ],
      ],
    );
  }

  Widget _gridTile(LibItem it) {
    return GestureDetector(
      onTap: () => _openFile(it.path),
      onLongPress: () => _itemMenu(it),
      child: ClipRRect(
        borderRadius: BorderRadius.circular(6),
        child: Stack(fit: StackFit.expand, children: [
          ColoredBox(
            color: Theme.of(context).colorScheme.surfaceContainerHighest,
            child: it.thumb == null
                ? Icon(_icon(it.cat), size: 36)
                : Image.network(
                    s.core.thumbUrl(it.thumb!),
                    fit: BoxFit.cover,
                    cacheWidth: 300, // decode small: smooth scrolling, tiny RAM
                    gaplessPlayback: true,
                    errorBuilder: (_, __, ___) => Icon(_icon(it.cat), size: 36),
                  ),
          ),
          if (it.cat == Cat.video)
            const Positioned(
              right: 6,
              bottom: 6,
              child: Icon(Icons.play_circle_fill, color: Colors.white, size: 22, shadows: [Shadow(blurRadius: 4)]),
            ),
        ]),
      ),
    );
  }

  Widget _flatList(List<LibItem> list) {
    return ListView.builder(
      physics: const AlwaysScrollableScrollPhysics(),
      itemCount: list.length,
      itemBuilder: (_, i) {
        final it = list[i];
        return ListTile(
          leading: Icon(_icon(it.cat)),
          title: Text(it.name, maxLines: 1, overflow: TextOverflow.ellipsis),
          subtitle: Text('${_size(it.size)}${it.folder.isEmpty ? '' : '  ·  ${it.folder}'}', maxLines: 1, overflow: TextOverflow.ellipsis),
          onTap: () => _openFile(it.path),
          trailing: IconButton(icon: const Icon(Icons.more_vert), onPressed: () => _itemMenu(it)),
        );
      },
    );
  }

  void _itemMenu(LibItem it) {
    showModalBottomSheet<void>(
      context: context,
      builder: (_) => SafeArea(
        child: Column(mainAxisSize: MainAxisSize.min, children: [
          ListTile(title: Text(it.name, maxLines: 1, overflow: TextOverflow.ellipsis), subtitle: Text(it.folder.isEmpty ? 'Drive' : it.folder)),
          ListTile(leading: const Icon(Icons.download), title: const Text('Download'), onTap: () { Navigator.pop(context); _download(it.path); }),
          ListTile(leading: const Icon(Icons.drive_file_rename_outline), title: const Text('Rename'), onTap: () { Navigator.pop(context); _rename(it.path, false); }),
          ListTile(leading: const Icon(Icons.delete_outline), title: const Text('Delete'), onTap: () { Navigator.pop(context); _delete(it.path, false); }),
        ]),
      ),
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

/// Same extension table the engine uses, for icons in the folder view.
int categoryOfName(String name) {
  final e = p.extension(name).toLowerCase();
  if (Thumbnailer.imageExts.contains(e) || const {'.tif', '.tiff', '.dng', '.avif'}.contains(e)) return Cat.photo;
  if (Thumbnailer.videoExts.contains(e) || const {'.mpg', '.mpeg', '.wmv', '.flv', '.ts'}.contains(e)) return Cat.video;
  if (const {'.mp3', '.m4a', '.flac', '.wav', '.ogg', '.aac', '.opus', '.wma', '.amr'}.contains(e)) return Cat.audio;
  if (const {'.pdf', '.doc', '.docx', '.xls', '.xlsx', '.ppt', '.pptx', '.txt', '.md', '.csv', '.rtf', '.odt', '.ods', '.odp', '.epub', '.json', '.xml', '.html'}.contains(e)) return Cat.doc;
  return Cat.other;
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
            _StorageSection(state: s),
            TextButton.icon(
              icon: const Icon(Icons.bug_report_outlined),
              label: const Text('Copy diagnostics (for support)'),
              onPressed: () async {
                final text = await s.diagnostics();
                await Clipboard.setData(ClipboardData(text: text));
                if (context.mounted) {
                  ScaffoldMessenger.of(context).showSnackBar(
                      const SnackBar(content: Text('Copied. It contains timings and errors only, no passwords or file contents.')));
                }
              },
            ),
            const Divider(),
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


String _fmt(int b) {
  const u = ['B', 'KB', 'MB', 'GB'];
  double v = b.toDouble();
  int i = 0;
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return '${v.toStringAsFixed(i == 0 ? 0 : 1)} ${u[i]}';
}

Future<int> _dirSize(Directory d, {bool topFilesOnly = false}) async {
  var total = 0;
  try {
    await for (final e in d.list(recursive: !topFilesOnly, followLinks: false)) {
      if (e is File) {
        try {
          total += await e.length();
        } catch (_) {}
      }
    }
  } catch (_) {}
  return total;
}

Future<void> _emptyDir(Directory d, {bool topFilesOnly = false}) async {
  try {
    await for (final e in d.list(followLinks: false)) {
      try {
        if (e is File) {
          await e.delete();
        } else if (!topFilesOnly && e is Directory) {
          await e.delete(recursive: true);
        }
      } catch (_) {}
    }
  } catch (_) {}
}

/// Shows how much space the app uses and lets the user free it.
class _StorageSection extends StatefulWidget {
  const _StorageSection({required this.state});
  final AppState state;
  @override
  State<_StorageSection> createState() => _StorageSectionState();
}

class _StorageSectionState extends State<_StorageSection> {
  int temp = 0, thumbs = 0, old = 0;
  bool busy = false;

  @override
  void initState() {
    super.initState();
    _measure();
  }

  Future<void> _measure() async {
    final t = await _dirSize(await getTemporaryDirectory());
    final o = Downloader.supported
        ? await _dirSize(await getApplicationDocumentsDirectory(), topFilesOnly: true)
        : 0;
    var th = 0;
    try {
      final r = await widget.state.core.rpc('melyqon/cache/info');
      th = (r['thumbBytes'] as num?)?.toInt() ?? 0;
    } catch (_) {}
    if (mounted) setState(() { temp = t; thumbs = th; old = o; });
  }

  Future<void> _clearCache() async {
    setState(() => busy = true);
    try {
      await FilePicker.platform.clearTemporaryFiles();
    } catch (_) {}
    await _emptyDir(await getTemporaryDirectory());
    try {
      await widget.state.core.rpc('melyqon/cache/clear');
    } catch (_) {}
    PaintingBinding.instance.imageCache.clear();
    await _measure();
    if (mounted) setState(() => busy = false);
  }

  Future<void> _deleteOld() async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (_) => AlertDialog(
        title: const Text('Delete old in-app downloads?'),
        content: Text('Frees ${_fmt(old)}. Older versions saved downloads inside the app. '
            'New downloads go to your phone\'s Downloads folder.'),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(context, true), child: const Text('Delete')),
        ],
      ),
    );
    if (ok != true) return;
    await _emptyDir(await getApplicationDocumentsDirectory(), topFilesOnly: true);
    await _measure();
  }

  @override
  Widget build(BuildContext context) {
    return Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
      ListTile(
        contentPadding: EdgeInsets.zero,
        title: const Text('Storage used by the app'),
        subtitle: Text('Temporary files ${_fmt(temp)}  ·  Previews ${_fmt(thumbs)}'
            '${old > 0 ? '  ·  Old downloads ${_fmt(old)}' : ''}'),
      ),
      Wrap(spacing: 8, children: [
        OutlinedButton(onPressed: busy ? null : _clearCache, child: Text(busy ? 'Clearing…' : 'Clear cache')),
        if (old > 0) OutlinedButton(onPressed: _deleteOld, child: const Text('Delete old downloads')),
      ]),
    ]);
  }
}
