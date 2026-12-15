package com.melyqon.cloudstorage.core

import android.content.res.AssetFileDescriptor
import android.database.Cursor
import android.database.MatrixCursor
import android.os.CancellationSignal
import android.os.Handler
import android.os.HandlerThread
import android.os.ParcelFileDescriptor
import android.os.ProxyFileDescriptorCallback
import android.os.storage.StorageManager
import android.provider.DocumentsContract.Document
import android.provider.DocumentsContract.Root
import android.provider.DocumentsProvider
import android.system.ErrnoException
import android.system.OsConstants
import android.webkit.MimeTypeMap
import melyqonmobile.Melyqonmobile
import org.json.JSONObject
import java.io.File
import java.io.FileNotFoundException
import java.net.HttpURLConnection
import java.net.URL
import java.net.URLEncoder

/**
 * Exposes the encrypted drive to Android's Files app and file pickers.
 *
 * Reads are served with HTTP Range requests straight from the engine (nothing
 * is copied to phone storage). Writes go to a temp file that is streamed into
 * the vault when the writer closes it and is then deleted.
 *
 * The vault must be unlocked in the app; otherwise the root shows empty.
 */
class MelyqonDocumentsProvider : DocumentsProvider() {
    private val thread = HandlerThread("melyqon-docs").apply { start() }
    private val handler by lazy { Handler(thread.looper) }

    private data class Conn(val addr: String, val token: String)

    private fun conn(): Conn {
        // Same data dir the app uses (path_provider's support dir is filesDir).
        // start() is idempotent: it returns the running engine's address.
        val data = File(context!!.filesDir, "core").absolutePath
        val j = JSONObject(Melyqonmobile.start(data, "1.0.0"))
        return Conn(j.getString("addr"), j.getString("token"))
    }

    private fun rpc(method: String, body: JSONObject): JSONObject {
        val c = conn()
        val u = URL("http://${c.addr}/rpc/$method")
        val h = u.openConnection() as HttpURLConnection
        h.requestMethod = "POST"
        h.setRequestProperty("Authorization", "Bearer ${c.token}")
        h.setRequestProperty("Content-Type", "application/json")
        h.doOutput = true
        h.outputStream.use { it.write(body.toString().toByteArray()) }
        val stream = if (h.responseCode < 400) h.inputStream else h.errorStream
        val text = stream.bufferedReader().readText()
        if (h.responseCode >= 400) throw FileNotFoundException(text)
        return JSONObject(text)
    }

    private fun vaultPath(docId: String) = docId.trimStart('/')
    private fun childId(parent: String, name: String) =
        (if (parent == "/") "" else parent.trimEnd('/')) + "/" + name

    private fun mime(name: String, dir: Boolean): String {
        if (dir) return Document.MIME_TYPE_DIR
        val ext = MimeTypeMap.getFileExtensionFromUrl(name.replace(" ", "_"))
        return MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext.lowercase()) ?: "application/octet-stream"
    }

    private val docCols = arrayOf(
        Document.COLUMN_DOCUMENT_ID, Document.COLUMN_DISPLAY_NAME, Document.COLUMN_MIME_TYPE,
        Document.COLUMN_SIZE, Document.COLUMN_LAST_MODIFIED, Document.COLUMN_FLAGS
    )

    private fun addRow(c: MatrixCursor, id: String, name: String, dir: Boolean, size: Long, mtime: Long) {
        var flags = Document.FLAG_SUPPORTS_DELETE or Document.FLAG_SUPPORTS_RENAME
        flags = flags or if (dir) Document.FLAG_DIR_SUPPORTS_CREATE else Document.FLAG_SUPPORTS_WRITE
        c.newRow().add(Document.COLUMN_DOCUMENT_ID, id).add(Document.COLUMN_DISPLAY_NAME, name)
            .add(Document.COLUMN_MIME_TYPE, mime(name, dir)).add(Document.COLUMN_SIZE, if (dir) null else size)
            .add(Document.COLUMN_LAST_MODIFIED, mtime).add(Document.COLUMN_FLAGS, flags)
    }

    override fun onCreate() = true

    override fun queryRoots(projection: Array<out String>?): Cursor {
        val c = MatrixCursor(projection ?: arrayOf(Root.COLUMN_ROOT_ID, Root.COLUMN_TITLE, Root.COLUMN_DOCUMENT_ID, Root.COLUMN_FLAGS, Root.COLUMN_ICON))
        c.newRow().add(Root.COLUMN_ROOT_ID, "melyqon").add(Root.COLUMN_TITLE, "Melyqon Cloud Storage")
            .add(Root.COLUMN_DOCUMENT_ID, "/").add(Root.COLUMN_FLAGS, Root.FLAG_SUPPORTS_CREATE or Root.FLAG_SUPPORTS_IS_CHILD)
            .add(Root.COLUMN_ICON, context!!.applicationInfo.icon)
        return c
    }

    override fun queryDocument(documentId: String, projection: Array<out String>?): Cursor {
        val c = MatrixCursor(projection ?: docCols)
        if (documentId == "/") { addRow(c, "/", "Melyqon Cloud Storage", true, 0, 0); return c }
        val r = rpc("operations/stat", JSONObject().put("fs", "mvault:").put("remote", vaultPath(documentId)))
        val it = r.optJSONObject("item") ?: throw FileNotFoundException(documentId)
        addRow(c, documentId, it.getString("Name"), it.optBoolean("IsDir"), it.optLong("Size"), 0)
        return c
    }

    override fun queryChildDocuments(parentDocumentId: String, projection: Array<out String>?, sortOrder: String?): Cursor {
        val c = MatrixCursor(projection ?: docCols)
        val r = try {
            rpc("operations/list", JSONObject().put("fs", "mvault:").put("remote", vaultPath(parentDocumentId)))
        } catch (e: Exception) { return c } // locked or empty
        val arr = r.optJSONArray("list") ?: return c
        for (i in 0 until arr.length()) {
            val o = arr.getJSONObject(i)
            addRow(c, childId(parentDocumentId, o.getString("Name")), o.getString("Name"), o.optBoolean("IsDir"), o.optLong("Size"), 0)
        }
        return c
    }

    override fun isChildDocument(parentDocumentId: String, documentId: String) =
        documentId.startsWith(parentDocumentId.trimEnd('/') + "/")

    override fun openDocument(documentId: String, mode: String, signal: CancellationSignal?): ParcelFileDescriptor {
        val sm = context!!.getSystemService(StorageManager::class.java)
        return if (mode.contains('w')) openForWrite(documentId, mode)
        else sm.openProxyFileDescriptor(ParcelFileDescriptor.MODE_READ_ONLY, RangeReader(documentId), handler)
    }

    private inner class RangeReader(private val docId: String) : ProxyFileDescriptorCallback() {
        private val size: Long by lazy {
            val c = queryDocument(docId, arrayOf(Document.COLUMN_SIZE))
            c.moveToFirst(); c.getLong(0)
        }
        override fun onGetSize() = size
        override fun onRead(offset: Long, size: Int, data: ByteArray): Int {
            val c = conn()
            val u = URL("http://${c.addr}/stream?t=${c.token}&p=${URLEncoder.encode(vaultPath(docId), "UTF-8")}")
            val h = u.openConnection() as HttpURLConnection
            h.setRequestProperty("Range", "bytes=$offset-${offset + size - 1}")
            try {
                if (h.responseCode == 416) return 0
                if (h.responseCode >= 400) throw ErrnoException("onRead", OsConstants.EIO)
                var n = 0
                h.inputStream.use { s -> while (n < size) { val r = s.read(data, n, size - n); if (r <= 0) break; n += r } }
                return n
            } finally { h.disconnect() }
        }
        override fun onRelease() {}
    }

    private fun openForWrite(docId: String, mode: String): ParcelFileDescriptor {
        val tmp = File.createTempFile("up", ".tmp", context!!.cacheDir)
        return ParcelFileDescriptor.open(tmp, ParcelFileDescriptor.parseMode(mode), handler) { err ->
            try {
                if (err == null) {
                    val c = conn()
                    val u = URL("http://${c.addr}/upload?t=${c.token}&p=${URLEncoder.encode(vaultPath(docId), "UTF-8")}")
                    val h = u.openConnection() as HttpURLConnection
                    h.requestMethod = "PUT"; h.doOutput = true
                    h.setFixedLengthStreamingMode(tmp.length())
                    tmp.inputStream().use { i -> h.outputStream.use { o -> i.copyTo(o, 256 * 1024) } }
                    h.responseCode; h.disconnect()
                }
            } finally { tmp.delete() } // never leave a plaintext copy on the phone
        }
    }

    override fun createDocument(parentDocumentId: String, mimeType: String, displayName: String): String {
        val id = childId(parentDocumentId, displayName)
        if (mimeType == Document.MIME_TYPE_DIR) {
            rpc("operations/mkdir", JSONObject().put("fs", "mvault:").put("remote", vaultPath(id)))
        }
        return id
    }

    override fun deleteDocument(documentId: String) {
        val dir = queryDocument(documentId, arrayOf(Document.COLUMN_MIME_TYPE)).let { it.moveToFirst(); it.getString(0) == Document.MIME_TYPE_DIR }
        rpc(if (dir) "operations/purge" else "operations/deletefile", JSONObject().put("fs", "mvault:").put("remote", vaultPath(documentId)))
    }

    override fun renameDocument(documentId: String, displayName: String): String {
        val parent = documentId.substringBeforeLast('/', "")
        val dst = "$parent/$displayName"
        rpc("operations/movefile", JSONObject().put("srcFs", "mvault:").put("srcRemote", vaultPath(documentId))
            .put("dstFs", "mvault:").put("dstRemote", vaultPath(dst)))
        return dst
    }
}
