package com.melyqon.cloudstorage.core;

import android.os.Handler;
import android.os.Looper;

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
        } else if ("stop".equals(call.method)) {
            Melyqonmobile.stop();
            result.success(null);
        } else {
            result.notImplemented();
        }
    }
}
