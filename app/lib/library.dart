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

/// A flat, decrypted index of the whole drive. Categories and search are done
/// here, on the device, because file names are encrypted for the server.
class Library extends ChangeNotifier {
  Library(this.core);
  final CoreClient core;

  List<LibItem> items = [];
  bool loading = false;
  bool loaded = false;
  String? error;

  Future<void> refresh({bool force = false}) async {
    if (loading) return;
    loading = true;
    error = null;
    notifyListeners();
    try {
      final r = await core.rpc('melyqon/library/list', {'force': force});
      if (r['ok'] == true) {
        items = [
          for (final m in (r['items'] as List? ?? []).cast<Map<String, dynamic>>())
            LibItem(
              m['p'] as String,
              (m['s'] as num).toInt(),
              (m['t'] as num).toInt(),
              (m['c'] as num?)?.toInt() ?? 0,
              m['th'] as String?,
            )
        ];
        loaded = true;
      } else {
        error = r['message'] as String? ?? 'Could not load your files.';
      }
    } catch (e) {
      error = e.toString();
    }
    loading = false;
    notifyListeners();
  }

  /// Newest first. [cat] null = every category. Every word of [query] must
  /// appear in the file name or its folder path.
  List<LibItem> by(int? cat, String query) {
    final words = query
        .toLowerCase()
        .split(RegExp(r'\s+'))
        .where((w) => w.isNotEmpty)
        .toList();
    return items.where((i) {
      if (cat != null && i.cat != cat) return false;
      if (words.isEmpty) return true;
      final hay = '${i.lower} ${i.path.toLowerCase()}';
      return words.every(hay.contains);
    }).toList(growable: false);
  }
}
