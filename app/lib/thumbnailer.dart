import 'dart:io';
import 'dart:typed_data';
import 'dart:ui' as ui;

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:image/image.dart' as img;
import 'package:path/path.dart' as p;

/// Makes a tiny JPEG preview (about 320 px wide, 10-20 KB) on the device that
/// owns the original, so nothing has to be downloaded later to recognise a
/// photo or video. The engine encrypts it with the user's vault key before it
/// leaves the device.
class Thumbnailer {
  static const _chan = MethodChannel('com.melyqon.cloudstorage/core');

  static const imageExts = {'.jpg', '.jpeg', '.png', '.gif', '.webp', '.bmp', '.heic', '.heif'};
  static const videoExts = {'.mp4', '.mkv', '.mov', '.webm', '.m4v', '.avi', '.3gp'};

  static Future<Uint8List?> make(String path) async {
    final ext = p.extension(path).toLowerCase();
    try {
      if (imageExts.contains(ext)) return await _image(path);
      if (videoExts.contains(ext) && (Platform.isAndroid || Platform.isIOS)) {
        // Native frame grab (MediaMetadataRetriever / AVAssetImageGenerator).
        return await _chan.invokeMethod<Uint8List>(
            'videoThumb', {'path': path, 'maxWidth': 320});
      }
    } catch (_) {
      // A missing preview is never fatal; the file just shows an icon.
    }
    return null;
  }

  static Future<Uint8List?> _image(String path) async {
    final file = File(path);
    if (await file.length() > 64 * 1024 * 1024) return null;
    final bytes = await file.readAsBytes();
    // The native codec decodes straight to the target size (low memory, fast).
    final codec = await ui.instantiateImageCodec(bytes, targetWidth: 320);
    final frame = await codec.getNextFrame();
    final image = frame.image;
    final data = await image.toByteData(format: ui.ImageByteFormat.rawRgba);
    final w = image.width, h = image.height;
    image.dispose();
    codec.dispose();
    if (data == null) return null;
    final raw = data.buffer.asUint8List(data.offsetInBytes, data.lengthInBytes);
    return compute(_encode, _Enc(raw, w, h)); // keep the UI thread free
  }
}

class _Enc {
  _Enc(this.rgba, this.w, this.h);
  final Uint8List rgba;
  final int w, h;
}

Uint8List _encode(_Enc a) {
  final im = img.Image.fromBytes(
    width: a.w,
    height: a.h,
    bytes: a.rgba.buffer,
    bytesOffset: a.rgba.offsetInBytes,
    numChannels: 4,
    order: img.ChannelOrder.rgba,
  );
  return Uint8List.fromList(img.encodeJpg(im, quality: 72));
}
