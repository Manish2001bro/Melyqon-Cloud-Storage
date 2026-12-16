package com.melyqon.cloudstorage.core;

import android.database.Cursor;
import android.database.MatrixCursor;
import android.os.CancellationSignal;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.ParcelFileDescriptor;
import android.os.ProxyFileDescriptorCallback;
import android.os.storage.StorageManager;
import android.provider.DocumentsContract.Document;
import android.provider.DocumentsContract.Root;
import android.provider.DocumentsProvider;
import android.system.ErrnoException;
import android.system.OsConstants;
import android.webkit.MimeTypeMap;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileNotFoundException;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.util.Locale;

import melyqonmobile.Melyqonmobile;

/**
 * Exposes the encrypted drive to Android's Files app and file pickers.
 * Reads use HTTP Range requests against the engine (nothing is copied to
 * phone storage). Writes go to a temp file that is streamed into the vault
 * when the writer closes it, then deleted. The vault must be unlocked in the
 * app; otherwise the root is empty.
 */
public class MelyqonDocumentsProvider extends DocumentsProvider {
    private static final String[] DOC_COLS = {
        Document.COLUMN_DOCUMENT_ID, Document.COLUMN_DISPLAY_NAME, Document.COLUMN_MIME_TYPE,
        Document.COLUMN_SIZE, Document.COLUMN_LAST_MODIFIED, Document.COLUMN_FLAGS
    };
    private static final String[] ROOT_COLS = {
        Root.COLUMN_ROOT_ID, Root.COLUMN_TITLE, Root.COLUMN_DOCUMENT_ID, Root.COLUMN_FLAGS, Root.COLUMN_ICON
    };

    private HandlerThread thread;
    private Handler handler;

    private static class Conn {
        String addr;
        String token;
    }

    @Override
    public boolean onCreate() {
        thread = new HandlerThread("melyqon-docs");
        thread.start();
        handler = new Handler(thread.getLooper());
        return true;
    }

    private Conn conn() throws FileNotFoundException {
        try {
            // Same data dir as the app (path_provider's support dir is filesDir).
            File data = new File(getContext().getFilesDir(), "core");
            JSONObject j = new JSONObject(Melyqonmobile.start(data.getAbsolutePath(), "1.0.0"));
            Conn c = new Conn();
            c.addr = j.getString("addr");
            c.token = j.getString("token");
            return c;
        } catch (Exception e) {
            throw new FileNotFoundException(String.valueOf(e.getMessage()));
        }
    }

    private JSONObject rpc(String method, JSONObject body) throws IOException {
        Conn c = conn();
        HttpURLConnection h = (HttpURLConnection) new URL("http://" + c.addr + "/rpc/" + method).openConnection();
        try {
            h.setRequestMethod("POST");
            h.setRequestProperty("Authorization", "Bearer " + c.token);
            h.setRequestProperty("Content-Type", "application/json");
            h.setDoOutput(true);
            try (OutputStream o = h.getOutputStream()) {
                o.write(body.toString().getBytes("UTF-8"));
            }
            int code = h.getResponseCode();
            InputStream in = code < 400 ? h.getInputStream() : h.getErrorStream();
            ByteArrayOutputStream buf = new ByteArrayOutputStream();
            byte[] tmp = new byte[8192];
            int n;
            while (in != null && (n = in.read(tmp)) > 0) buf.write(tmp, 0, n);
            String text = buf.toString("UTF-8");
            if (code >= 400) throw new FileNotFoundException(text);
            return new JSONObject(text);
        } catch (JSONException e) {
            throw new IOException(e);
        } finally {
            h.disconnect();
        }
    }

    private static String vaultPath(String docId) {
        int i = 0;
        while (i < docId.length() && docId.charAt(i) == '/') i++;
        return docId.substring(i);
    }

    private static String childId(String parent, String name) {
        String p = "/".equals(parent) ? "" : parent.replaceAll("/+$", "");
        return p + "/" + name;
    }

    private static String mime(String name, boolean dir) {
        if (dir) return Document.MIME_TYPE_DIR;
        int dot = name.lastIndexOf('.');
        if (dot >= 0) {
            String m = MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substring(dot + 1).toLowerCase(Locale.ROOT));
            if (m != null) return m;
        }
        return "application/octet-stream";
    }

    private static void addRow(MatrixCursor c, String id, String name, boolean dir, long size) {
        int flags = Document.FLAG_SUPPORTS_DELETE | Document.FLAG_SUPPORTS_RENAME
            | (dir ? Document.FLAG_DIR_SUPPORTS_CREATE : Document.FLAG_SUPPORTS_WRITE);
        c.newRow().add(Document.COLUMN_DOCUMENT_ID, id).add(Document.COLUMN_DISPLAY_NAME, name)
            .add(Document.COLUMN_MIME_TYPE, mime(name, dir)).add(Document.COLUMN_SIZE, dir ? null : (Object) size)
            .add(Document.COLUMN_LAST_MODIFIED, null).add(Document.COLUMN_FLAGS, flags);
    }

    @Override
    public Cursor queryRoots(String[] projection) {
        MatrixCursor c = new MatrixCursor(projection != null ? projection : ROOT_COLS);
        c.newRow().add(Root.COLUMN_ROOT_ID, "melyqon").add(Root.COLUMN_TITLE, "Melyqon Cloud Storage")
            .add(Root.COLUMN_DOCUMENT_ID, "/")
            .add(Root.COLUMN_FLAGS, Root.FLAG_SUPPORTS_CREATE | Root.FLAG_SUPPORTS_IS_CHILD)
            .add(Root.COLUMN_ICON, getContext().getApplicationInfo().icon);
        return c;
    }

    @Override
    public Cursor queryDocument(String documentId, String[] projection) throws FileNotFoundException {
        MatrixCursor c = new MatrixCursor(projection != null ? projection : DOC_COLS);
        if ("/".equals(documentId)) {
            addRow(c, "/", "Melyqon Cloud Storage", true, 0);
            return c;
        }
        try {
            JSONObject r = rpc("operations/stat", new JSONObject().put("fs", "mvault:").put("remote", vaultPath(documentId)));
            JSONObject it = r.optJSONObject("item");
            if (it == null) throw new FileNotFoundException(documentId);
            addRow(c, documentId, it.getString("Name"), it.optBoolean("IsDir"), it.optLong("Size"));
        } catch (JSONException e) {
            throw new FileNotFoundException(documentId);
        } catch (FileNotFoundException e) {
            throw e;
        } catch (IOException e) {
            throw new FileNotFoundException(String.valueOf(e.getMessage()));
        }
        return c;
    }

    @Override
    public Cursor queryChildDocuments(String parentDocumentId, String[] projection, String sortOrder) {
        MatrixCursor c = new MatrixCursor(projection != null ? projection : DOC_COLS);
        try {
            JSONObject r = rpc("operations/list", new JSONObject().put("fs", "mvault:").put("remote", vaultPath(parentDocumentId)));
            JSONArray arr = r.optJSONArray("list");
            if (arr == null) return c;
            for (int i = 0; i < arr.length(); i++) {
                JSONObject o = arr.getJSONObject(i);
                addRow(c, childId(parentDocumentId, o.getString("Name")), o.getString("Name"), o.optBoolean("IsDir"), o.optLong("Size"));
            }
        } catch (Exception e) {
            // locked or empty: show an empty folder
        }
        return c;
    }

    @Override
    public boolean isChildDocument(String parentDocumentId, String documentId) {
        return documentId.startsWith(parentDocumentId.replaceAll("/+$", "") + "/");
    }

    @Override
    public ParcelFileDescriptor openDocument(String documentId, String mode, CancellationSignal signal) throws FileNotFoundException {
        if (mode.contains("w")) return openForWrite(documentId, mode);
        StorageManager sm = getContext().getSystemService(StorageManager.class);
        try {
            return sm.openProxyFileDescriptor(ParcelFileDescriptor.MODE_READ_ONLY, new RangeReader(documentId), handler);
        } catch (IOException e) {
            throw new FileNotFoundException(String.valueOf(e.getMessage()));
        }
    }

    private class RangeReader extends ProxyFileDescriptorCallback {
        private final String docId;
        private long size = -1;

        RangeReader(String docId) {
            this.docId = docId;
        }

        @Override
        public long onGetSize() throws ErrnoException {
            if (size < 0) {
                try {
                    Cursor c = queryDocument(docId, new String[] {Document.COLUMN_SIZE});
                    c.moveToFirst();
                    size = c.getLong(0);
                    c.close();
                } catch (Exception e) {
                    throw new ErrnoException("onGetSize", OsConstants.EIO);
                }
            }
            return size;
        }

        @Override
        public int onRead(long offset, int len, byte[] data) throws ErrnoException {
            HttpURLConnection h = null;
            try {
                Conn c = conn();
                String p = URLEncoder.encode(vaultPath(docId), "UTF-8");
                h = (HttpURLConnection) new URL("http://" + c.addr + "/stream?t=" + c.token + "&p=" + p).openConnection();
                h.setRequestProperty("Range", "bytes=" + offset + "-" + (offset + len - 1));
                int code = h.getResponseCode();
                if (code == 416) return 0;
                if (code >= 400) throw new ErrnoException("onRead", OsConstants.EIO);
                int n = 0;
                try (InputStream s = h.getInputStream()) {
                    while (n < len) {
                        int r = s.read(data, n, len - n);
                        if (r <= 0) break;
                        n += r;
                    }
                }
                return n;
            } catch (ErrnoException e) {
                throw e;
            } catch (Exception e) {
                throw new ErrnoException("onRead", OsConstants.EIO);
            } finally {
                if (h != null) h.disconnect();
            }
        }

        @Override
        public void onRelease() {}
    }

    private ParcelFileDescriptor openForWrite(final String docId, String mode) throws FileNotFoundException {
        final File tmp;
        try {
            tmp = File.createTempFile("up", ".tmp", getContext().getCacheDir());
        } catch (IOException e) {
            throw new FileNotFoundException(String.valueOf(e.getMessage()));
        }
        try {
            return ParcelFileDescriptor.open(tmp, ParcelFileDescriptor.parseMode(mode), handler, err -> {
                try {
                    if (err == null) {
                        Conn c = conn();
                        String p = URLEncoder.encode(vaultPath(docId), "UTF-8");
                        HttpURLConnection h = (HttpURLConnection) new URL("http://" + c.addr + "/upload?t=" + c.token + "&p=" + p).openConnection();
                        h.setRequestMethod("PUT");
                        h.setDoOutput(true);
                        h.setFixedLengthStreamingMode(tmp.length());
                        try (InputStream in = new FileInputStream(tmp); OutputStream out = h.getOutputStream()) {
                            byte[] buf = new byte[256 * 1024];
                            int n;
                            while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                        }
                        h.getResponseCode();
                        h.disconnect();
                    }
                } catch (Exception ignored) {
                } finally {
                    tmp.delete(); // never leave a plaintext copy on the phone
                }
            });
        } catch (IOException e) {
            tmp.delete();
            throw new FileNotFoundException(String.valueOf(e.getMessage()));
        }
    }

    @Override
    public String createDocument(String parentDocumentId, String mimeType, String displayName) throws FileNotFoundException {
        String id = childId(parentDocumentId, displayName);
        if (Document.MIME_TYPE_DIR.equals(mimeType)) {
            try {
                rpc("operations/mkdir", new JSONObject().put("fs", "mvault:").put("remote", vaultPath(id)));
            } catch (Exception e) {
                throw new FileNotFoundException(String.valueOf(e.getMessage()));
            }
        }
        return id;
    }

    @Override
    public void deleteDocument(String documentId) throws FileNotFoundException {
        try {
            Cursor c = queryDocument(documentId, new String[] {Document.COLUMN_MIME_TYPE});
            c.moveToFirst();
            boolean dir = Document.MIME_TYPE_DIR.equals(c.getString(0));
            c.close();
            rpc(dir ? "operations/purge" : "operations/deletefile",
                new JSONObject().put("fs", "mvault:").put("remote", vaultPath(documentId)));
        } catch (FileNotFoundException e) {
            throw e;
        } catch (Exception e) {
            throw new FileNotFoundException(String.valueOf(e.getMessage()));
        }
    }

    @Override
    public String renameDocument(String documentId, String displayName) throws FileNotFoundException {
        int slash = documentId.lastIndexOf('/');
        String dst = (slash > 0 ? documentId.substring(0, slash) : "") + "/" + displayName;
        try {
            rpc("operations/movefile", new JSONObject().put("srcFs", "mvault:").put("srcRemote", vaultPath(documentId))
                .put("dstFs", "mvault:").put("dstRemote", vaultPath(dst)));
        } catch (Exception e) {
            throw new FileNotFoundException(String.valueOf(e.getMessage()));
        }
        return dst;
    }
}
