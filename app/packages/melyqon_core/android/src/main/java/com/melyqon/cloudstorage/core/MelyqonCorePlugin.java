package com.melyqon.cloudstorage.core;

import android.app.Activity;
import android.content.ContentResolver;
import android.content.ContentValues;
import android.content.Context;
import android.content.Intent;
import android.database.Cursor;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Matrix;
import android.media.MediaMetadataRetriever;
import android.net.Uri;
import android.os.Build;
import android.os.ParcelFileDescriptor;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.DocumentsContract;
import android.provider.MediaStore;
import android.provider.OpenableColumns;
import android.webkit.MimeTypeMap;

import java.io.ByteArrayOutputStream;
import java.util.ArrayList;
import java.util.List;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.util.HashMap;
import java.util.Locale;
import java.util.Map;

import io.flutter.embedding.engine.plugins.FlutterPlugin;
import io.flutter.embedding.engine.plugins.activity.ActivityAware;
import io.flutter.embedding.engine.plugins.activity.ActivityPluginBinding;
import io.flutter.plugin.common.MethodCall;
import io.flutter.plugin.common.MethodChannel;
import io.flutter.plugin.common.PluginRegistry;
import melyqonmobile.Melyqonmobile;

public class MelyqonCorePlugin implements FlutterPlugin, MethodChannel.MethodCallHandler,
        ActivityAware, PluginRegistry.ActivityResultListener {
    private static final int REQ_PICK = 7311;
    private Activity activity;
    private MethodChannel.Result pendingPick;

    private MethodChannel channel;
    private Context appContext;
    private final Handler ui = new Handler(Looper.getMainLooper());

    @Override
    public void onAttachedToEngine(FlutterPluginBinding binding) {
        appContext = binding.getApplicationContext();
        channel = new MethodChannel(binding.getBinaryMessenger(), "com.melyqon.cloudstorage/core");
        channel.setMethodCallHandler(this);
    }

    @Override
    public void onDetachedFromEngine(FlutterPluginBinding binding) {
        channel.setMethodCallHandler(null);
    }

    @Override
    public void onAttachedToActivity(ActivityPluginBinding b) {
        activity = b.getActivity();
        b.addActivityResultListener(this);
    }

    @Override
    public void onDetachedFromActivityForConfigChanges() {
        activity = null;
    }

    @Override
    public void onReattachedToActivityForConfigChanges(ActivityPluginBinding b) {
        activity = b.getActivity();
        b.addActivityResultListener(this);
    }

    @Override
    public void onDetachedFromActivity() {
        activity = null;
    }

    @Override
    public boolean onActivityResult(int requestCode, int resultCode, Intent data) {
        if (requestCode != REQ_PICK) return false;
        MethodChannel.Result r = pendingPick;
        pendingPick = null;
        if (r == null) return true;
        List<Map<String, Object>> out = new ArrayList<>();
        if (resultCode == Activity.RESULT_OK && data != null) {
            List<Uri> uris = new ArrayList<>();
            if (data.getClipData() != null) {
                for (int i = 0; i < data.getClipData().getItemCount(); i++) {
                    uris.add(data.getClipData().getItemAt(i).getUri());
                }
            } else if (data.getData() != null) {
                uris.add(data.getData());
            }
            ContentResolver cr = appContext.getContentResolver();
            for (Uri u : uris) {
                Map<String, Object> m = new HashMap<>();
                m.put("uri", u.toString());
                String name = "file";
                long size = -1;
                long modified = 0;
                try (Cursor c = cr.query(u, null, null, null, null)) {
                    if (c != null && c.moveToFirst()) {
                        int ni = c.getColumnIndex(OpenableColumns.DISPLAY_NAME);
                        int si = c.getColumnIndex(OpenableColumns.SIZE);
                        int mi = c.getColumnIndex(DocumentsContract.Document.COLUMN_LAST_MODIFIED);
                        if (ni >= 0) name = c.getString(ni);
                        if (si >= 0 && !c.isNull(si)) size = c.getLong(si);
                        if (mi >= 0 && !c.isNull(mi)) modified = c.getLong(mi);
                    }
                } catch (Exception ignored) {
                }
                String mime = cr.getType(u);
                m.put("name", name);
                m.put("size", size);
                m.put("modified", modified);
                m.put("mime", mime == null ? mimeOf(name) : mime);
                out.add(m);
            }
        }
        r.success(out);
        return true;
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
        } else if ("saveDownload".equals(call.method)) {
            final String url = call.argument("url");
            final String name = call.argument("name");
            final String id = call.argument("id");
            new Thread(() -> {
                try {
                    final String saved = saveToDownloads(id, url, name);
                    ui.post(() -> result.success(saved));
                } catch (Exception e) {
                    final String m = String.valueOf(e.getMessage());
                    ui.post(() -> result.error("download", m, null));
                }
            }).start();
        } else if ("openUri".equals(call.method)) {
            String uri = call.argument("uri");
            String name = call.argument("name");
            try {
                Intent i = new Intent(Intent.ACTION_VIEW);
                i.setDataAndType(Uri.parse(uri), mimeOf(name));
                i.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION | Intent.FLAG_ACTIVITY_NEW_TASK);
                appContext.startActivity(i);
                result.success(true);
            } catch (Exception e) {
                result.success(false);
            }
        } else if ("pickFiles".equals(call.method)) {
            if (activity == null) {
                result.error("pick", "No activity", null);
            } else if (pendingPick != null) {
                result.error("pick", "A picker is already open", null);
            } else {
                List<String> types = call.argument("mimeTypes");
                Intent i = new Intent(Intent.ACTION_OPEN_DOCUMENT);
                i.addCategory(Intent.CATEGORY_OPENABLE);
                i.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true);
                if (types != null && types.size() == 1) {
                    i.setType(types.get(0));
                } else {
                    i.setType("*/*");
                    if (types != null && types.size() > 1) {
                        i.putExtra(Intent.EXTRA_MIME_TYPES, types.toArray(new String[0]));
                    }
                }
                pendingPick = result;
                activity.startActivityForResult(i, REQ_PICK);
            }
        } else if ("openFd".equals(call.method)) {
            final String uri = call.argument("uri");
            new Thread(() -> {
                try {
                    // The engine takes ownership of this descriptor and reads the
                    // file straight from its source: nothing is copied to the phone.
                    ParcelFileDescriptor pfd = appContext.getContentResolver().openFileDescriptor(Uri.parse(uri), "r");
                    if (pfd == null) throw new Exception("Cannot open file");
                    final int fd = pfd.detachFd();
                    ui.post(() -> result.success(fd));
                } catch (Exception e) {
                    final String m = String.valueOf(e.getMessage());
                    ui.post(() -> result.error("openFd", m, null));
                }
            }).start();
        } else if ("thumbFromUri".equals(call.method)) {
            final String uri = call.argument("uri");
            final String mime = call.argument("mime");
            Integer mw = call.argument("maxWidth");
            final int maxW = mw == null ? 320 : mw;
            new Thread(() -> {
                byte[] out = null;
                try {
                    out = makeThumb(Uri.parse(uri), mime, maxW);
                } catch (Throwable ignored) {
                }
                final byte[] res = out;
                ui.post(() -> result.success(res));
            }).start();
        } else if ("keepAlive".equals(call.method)) {
            Boolean on = call.argument("on");
            String text = call.argument("text");
            Intent svc = new Intent(appContext, TransferService.class);
            svc.putExtra("text", text == null ? "Transferring files" : text);
            try {
                if (Boolean.TRUE.equals(on)) {
                    if (Build.VERSION.SDK_INT >= 33 && activity != null
                            && appContext.checkSelfPermission("android.permission.POST_NOTIFICATIONS")
                            != android.content.pm.PackageManager.PERMISSION_GRANTED) {
                        activity.requestPermissions(new String[] {"android.permission.POST_NOTIFICATIONS"}, 7312);
                    }
                    appContext.startForegroundService(svc);
                } else {
                    appContext.stopService(svc);
                }
            } catch (Exception ignored) {
                // never let a notification problem break a transfer
            }
            result.success(null);
        } else if ("stop".equals(call.method)) {
            Melyqonmobile.stop();
            result.success(null);
        } else {
            result.notImplemented();
        }
    }

    private static String mimeOf(String name) {
        int dot = name == null ? -1 : name.lastIndexOf('.');
        if (dot >= 0) {
            String m = MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substring(dot + 1).toLowerCase(Locale.ROOT));
            if (m != null) return m;
        }
        return "application/octet-stream";
    }

    /**
     * Streams a decrypted file from the engine straight into the phone's public
     * Downloads/Melyqon folder (MediaStore). Nothing is written inside the app's
     * private storage, so downloads never grow the app's "Data" or "Cache".
     */
    private String saveToDownloads(String id, String url, String name) throws Exception {
        ContentResolver cr = appContext.getContentResolver();
        Uri target = null;
        File legacy = null;
        OutputStream out;
        if (Build.VERSION.SDK_INT >= 29) {
            ContentValues v = new ContentValues();
            v.put(MediaStore.Downloads.DISPLAY_NAME, name);
            v.put(MediaStore.Downloads.MIME_TYPE, mimeOf(name));
            v.put(MediaStore.Downloads.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/Melyqon");
            v.put(MediaStore.Downloads.IS_PENDING, 1);
            target = cr.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, v);
            if (target == null) throw new Exception("Cannot create the file in Downloads");
            out = cr.openOutputStream(target);
        } else {
            // Android 8/9 would need a storage permission; use the app's own
            // external Downloads folder instead (visible in Files).
            File dir = appContext.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS);
            legacy = new File(dir, name);
            out = new FileOutputStream(legacy);
        }
        if (out == null) throw new Exception("Cannot open the destination file");
        HttpURLConnection h = null;
        boolean ok = false;
        try {
            h = (HttpURLConnection) new URL(url).openConnection();
            int code = h.getResponseCode();
            if (code >= 400) throw new Exception("Server returned " + code);
            long total = h.getContentLengthLong();
            long done = 0, lastReport = 0;
            byte[] buf = new byte[256 * 1024];
            try (InputStream in = h.getInputStream()) {
                int n;
                while ((n = in.read(buf)) > 0) {
                    out.write(buf, 0, n);
                    done += n;
                    long now = System.currentTimeMillis();
                    if (now - lastReport > 250) {
                        lastReport = now;
                        report(id, done, total);
                    }
                }
            }
            out.flush();
            report(id, done, total);
            ok = true;
        } finally {
            try {
                if (out != null) out.close();
            } catch (Exception ignored) {
            }
            if (h != null) h.disconnect();
            if (!ok) { // never leave a half-written file behind
                if (target != null) cr.delete(target, null, null);
                if (legacy != null) legacy.delete();
            }
        }
        if (target != null) {
            ContentValues done = new ContentValues();
            done.put(MediaStore.Downloads.IS_PENDING, 0);
            cr.update(target, done, null, null);
            return target.toString();
        }
        return Uri.fromFile(legacy).toString();
    }

    private void report(String id, long done, long total) {
        final Map<String, Object> m = new HashMap<>();
        m.put("id", id);
        m.put("done", done);
        m.put("total", total);
        ui.post(() -> channel.invokeMethod("dlProgress", m));
    }

    /** Small JPEG preview made straight from the content URI (no file copy). */
    private byte[] makeThumb(Uri uri, String mime, int maxW) throws Exception {
        ContentResolver cr = appContext.getContentResolver();
        Bitmap b;
        if (mime != null && mime.startsWith("video/")) {
            MediaMetadataRetriever r = new MediaMetadataRetriever();
            try {
                r.setDataSource(appContext, uri);
                b = r.getFrameAtTime(1_000_000L, MediaMetadataRetriever.OPTION_CLOSEST_SYNC);
                if (b == null) b = r.getFrameAtTime();
            } finally {
                try {
                    r.release();
                } catch (Exception ignored) {
                }
            }
        } else {
            BitmapFactory.Options o = new BitmapFactory.Options();
            o.inJustDecodeBounds = true;
            try (InputStream in = cr.openInputStream(uri)) {
                BitmapFactory.decodeStream(in, null, o);
            }
            if (o.outWidth <= 0) return null;
            int sample = 1;
            while (o.outWidth / (sample * 2) >= maxW) sample *= 2;
            o.inJustDecodeBounds = false;
            o.inSampleSize = sample; // decode small: low memory even for 50 MP photos
            try (InputStream in = cr.openInputStream(uri)) {
                b = BitmapFactory.decodeStream(in, null, o);
            }
            if (b != null) {
                int rot = 0;
                try (InputStream in = cr.openInputStream(uri)) {
                    int ori = new android.media.ExifInterface(in)
                        .getAttributeInt(android.media.ExifInterface.TAG_ORIENTATION, 1);
                    if (ori == 6) rot = 90;
                    else if (ori == 3) rot = 180;
                    else if (ori == 8) rot = 270;
                } catch (Exception ignored) {
                }
                if (rot != 0) {
                    Matrix m = new Matrix();
                    m.postRotate(rot);
                    b = Bitmap.createBitmap(b, 0, 0, b.getWidth(), b.getHeight(), m, true);
                }
            }
        }
        if (b == null) return null;
        if (b.getWidth() > maxW) {
            int h = Math.max(1, b.getHeight() * maxW / b.getWidth());
            b = Bitmap.createScaledBitmap(b, maxW, h, true);
        }
        ByteArrayOutputStream bos = new ByteArrayOutputStream();
        b.compress(Bitmap.CompressFormat.JPEG, 72, bos);
        return bos.toByteArray();
    }
}
