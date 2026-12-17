import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/foundation.dart';
import 'package:path/path.dart' as p;

import 'core_client.dart';

/// Categories match the engine's codes (see melyqon/core/library.go).
class Cat {
  static const other = 0, photo = 1, video = 2, doc = 3, audio = 4;
}

class LibItem {
  LibItem(this.path, this.size, this.time, this.cat, this.thumb)
      : name = p.posix.basename(path),
        lower = p.posix.basename(path).toLowerCase();
  final String path, name, lower;
  final int size, time, cat;
  final String? thumb; // id of the encrypted thumbnail, if one exists

  String get folder {
    final d = p.posix.dirname(path);
    return d == '.' ? '' : d;
  }
}

/// Result of parsing the engine's listing, produced in a background isolate.
class _Parsed {
  _Parsed(this.ok, this.message, this.items, this.stale);
  final bool ok;
  final String? message;
  final List<LibItem> items;
  final bool stale; // an instant snapshot from the last session
}

_Parsed _parseLibrary(Uint8List body) {
  final j = jsonDecode(utf8.decode(body)) as Map<String, dynamic>;
  if (j['ok'] != true) return _Parsed(false, j['message'] as String?, const [], false);
  final raw = (j['items'] as List? ?? const []);
  final out = List<LibItem>.generate(raw.length, (i) {
    final m = raw[i] as Map<String, dynamic>;
    return LibItem(m['p'] as String, (m['s'] as num).toInt(), (m['t'] as num).toInt(),
        (m['c'] as num?)?.toInt() ?? 0, m['th'] as String?);
  }, growable: false);
  return _Parsed(true, null, out, j['stale'] == true);
}

/// A flat, decrypted index of the whole drive. Categories and search are done
/// here, on the device, because file names are encrypted for the server.
class Library extends ChangeNotifier {
  Library(this.core);
  final CoreClient core;

  List<LibItem> items = [];
  bool loading = false;
  bool loaded = false;
  String? error;
  int _version = 0;
  bool _again = false; // a refresh was requested while one was running
  bool _againForce = false;

  Future<void> refresh({bool force = false}) async {
    if (loading) {
      _again = true; // never drop a request: run once more when this one ends
      _againForce = _againForce || force;
      return;
    }
    loading = true;
    error = null;
    var staleNow = false;
    notifyListeners();
    try {
      final r = await core.rpcParsed('melyqon/library/list', {'force': force}, _parseLibrary);
      if (r.ok) {
        items = r.items;
        loaded = true;
        staleNow = r.stale;
        _version++;
        _memoKey = null;
      } else {
        error = r.message ?? 'Could not load your files.';
      }
    } catch (e) {
      error = e.toString();
    }
    loading = false;
    notifyListeners();
    if (staleNow) {
      // We showed last session's snapshot instantly; now fetch the real list.
      unawaited(refresh(force: true));
    }
    if (_again) {
      final f = _againForce;
      _again = false;
      _againForce = false;
      unawaited(refresh(force: f));
    }
  }

  /// Folders and files directly inside [dir], from the in-memory index, so
  /// opening a folder is instant (the network listing then refines it).
  ({List<String> folders, List<LibItem> files}) folderView(String dir) {
    final prefix = dir.isEmpty ? '' : '$dir/';
    final folders = <String>{};
    final files = <LibItem>[];
    for (final i in items) {
      if (!i.path.startsWith(prefix)) continue;
      final rest = i.path.substring(prefix.length);
      final slash = rest.indexOf('/');
      if (slash < 0) {
        files.add(i);
      } else {
        folders.add(rest.substring(0, slash));
      }
    }
    return (
      folders: folders.toList()..sort((a, b) => a.toLowerCase().compareTo(b.toLowerCase())),
      files: files..sort((a, b) => a.lower.compareTo(b.lower)),
    );
  }

  String? _memoKey;
  List<LibItem> _memo = const [];

  /// Newest first. [cat] null = every category. Every word of [query] must
  /// appear in the file name or its folder path. The last result is memoised,
  /// so rebuilds that do not change the filter cost nothing.
  List<LibItem> by(int? cat, String query) {
    final key = '$_version|$cat|${query.trim().toLowerCase()}';
    if (key == _memoKey) return _memo;
    final words = query
        .toLowerCase()
        .split(RegExp(r'\s+'))
        .where((w) => w.isNotEmpty)
        .toList();
    _memo = items.where((i) {
      if (cat != null && i.cat != cat) return false;
      if (words.isEmpty) return true;
      final hay = '${i.lower} ${i.path.toLowerCase()}';
      return words.every(hay.contains);
    }).toList(growable: false);
    _memoKey = key;
    return _memo;
  }
}
