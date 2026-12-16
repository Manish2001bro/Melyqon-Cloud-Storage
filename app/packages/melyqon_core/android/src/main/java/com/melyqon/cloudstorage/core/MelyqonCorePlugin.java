package com.melyqon.cloudstorage.core;

import android.graphics.Bitmap;
import android.media.MediaMetadataRetriever;
import android.os.Handler;
import android.os.Looper;

import java.io.ByteArrayOutputStream;

import io.flutter.embedding.engine.plugins.FlutterPlugin;
import io.flutter.plugin.common.MethodCall;
import io.flutter.plugin.common.MethodChannel;
import melyqonmobile.Melyqonmobile;

public class MelyqonCorePlugin implements FlutterPlugin, MethodChannel.MethodCallHandler {
    private MethodChannel channel;
    private final Handler ui = new Handler(Looper.getMainLooper());

    @Override
    public void onAttachedToEngine(FlutterPluginBinding binding) {
        channel = new MethodChannel(binding.getBinaryMessenger(), "com.melyqon.cloudstorage/core");
        channel.setMethodCallHandler(this);
    }

    @Override
    public void onDetachedFromEngine(FlutterPluginBinding binding) {
        channel.setMethodCallHandler(null);
    }

    @Override
    public void onMethodCall(MethodCall call, final MethodChannel.Result result) {
        if ("start".equals(call.method)) {
            final String dir = call.argument("dataDir");
            String v = call.argument("version");
            final String ver = v == null ? "dev" : v;
            new Thread(() -> {
                try {
                    final String s = Melyqonmobile.start(dir, ver);
                    ui.post(() -> result.success(s));
                } catch (Exception e) {
                    final String m = String.valueOf(e.getMessage());
                    ui.post(() -> result.error("core", m, null));
                }
            }).start();
        } else if ("videoThumb".equals(call.method)) {
            final String path = call.argument("path");
            Integer mw = call.argument("maxWidth");
            final int maxW = mw == null ? 320 : mw;
            new Thread(() -> {
                MediaMetadataRetriever r = new MediaMetadataRetriever();
                byte[] out = null;
                try {
                    r.setDataSource(path);
                    Bitmap b = r.getFrameAtTime(1_000_000L, MediaMetadataRetriever.OPTION_CLOSEST_SYNC);
                    if (b == null) b = r.getFrameAtTime();
                    if (b != null) {
                        if (b.getWidth() > maxW) {
                            int h = Math.max(1, b.getHeight() * maxW / b.getWidth());
                            b = Bitmap.createScaledBitmap(b, maxW, h, true);
                        }
                        ByteArrayOutputStream bos = new ByteArrayOutputStream();
                        b.compress(Bitmap.CompressFormat.JPEG, 70, bos);
                        out = bos.toByteArray();
                    }
                } catch (Exception ignored) {
                } finally {
                    try {
                        r.release();
                    } catch (Exception ignored) {
                    }
                }
                final byte[] res = out;
                ui.post(() -> result.success(res));
            }).start();
        } else if ("stop".equals(call.method)) {
            Melyqonmobile.stop();
            result.success(null);
        } else {
            result.notImplemented();
        }
    }
}
