package com.melyqon.cloudstorage.core

import android.os.Handler
import android.os.Looper
import io.flutter.embedding.engine.plugins.FlutterPlugin
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import melyqonmobile.Melyqonmobile

class MelyqonCorePlugin : FlutterPlugin, MethodChannel.MethodCallHandler {
    private lateinit var channel: MethodChannel
    private val ui = Handler(Looper.getMainLooper())

    override fun onAttachedToEngine(b: FlutterPlugin.FlutterPluginBinding) {
        channel = MethodChannel(b.binaryMessenger, "com.melyqon.cloudstorage/core")
        channel.setMethodCallHandler(this)
    }

    override fun onDetachedFromEngine(b: FlutterPlugin.FlutterPluginBinding) {
        channel.setMethodCallHandler(null)
    }

    override fun onMethodCall(call: MethodCall, result: MethodChannel.Result) {
        when (call.method) {
            "start" -> {
                val dir = call.argument<String>("dataDir")!!
                val ver = call.argument<String>("version") ?: "dev"
                Thread {
                    try {
                        val s = Melyqonmobile.start(dir, ver)
                        ui.post { result.success(s) }
                    } catch (e: Exception) {
                        ui.post { result.error("core", e.message, null) }
                    }
                }.start()
            }
            "stop" -> { Melyqonmobile.stop(); result.success(null) }
            else -> result.notImplemented()
        }
    }
}
