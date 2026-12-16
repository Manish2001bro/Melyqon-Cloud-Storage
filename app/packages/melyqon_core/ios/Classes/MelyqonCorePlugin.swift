import AVFoundation
import Flutter
import UIKit
import Melyqonmobile

public class MelyqonCorePlugin: NSObject, FlutterPlugin {
  public static func register(with registrar: FlutterPluginRegistrar) {
    let channel = FlutterMethodChannel(name: "com.melyqon.cloudstorage/core",
                                       binaryMessenger: registrar.messenger())
    registrar.addMethodCallDelegate(MelyqonCorePlugin(), channel: channel)
  }

  public func handle(_ call: FlutterMethodCall, result: @escaping FlutterResult) {
    switch call.method {
    case "start":
      guard let args = call.arguments as? [String: Any],
            let dir = args["dataDir"] as? String else { result(FlutterMethodNotImplemented); return }
      let ver = (args["version"] as? String) ?? "dev"
      DispatchQueue.global().async {
        var err: NSError?
        let s = MelyqonmobileStart(dir, ver, &err)
        DispatchQueue.main.async {
          if let e = err { result(FlutterError(code: "core", message: e.localizedDescription, details: nil)) }
          else { result(s) }
        }
      }
    case "videoThumb":
      guard let args = call.arguments as? [String: Any],
            let path = args["path"] as? String else { result(nil); return }
      let maxW = (args["maxWidth"] as? Int) ?? 320
      DispatchQueue.global().async {
        let gen = AVAssetImageGenerator(asset: AVURLAsset(url: URL(fileURLWithPath: path)))
        gen.appliesPreferredTrackTransform = true
        gen.maximumSize = CGSize(width: maxW, height: maxW)
        var out: FlutterStandardTypedData? = nil
        if let cg = try? gen.copyCGImage(at: CMTime(seconds: 1, preferredTimescale: 600), actualTime: nil),
           let jpg = UIImage(cgImage: cg).jpegData(compressionQuality: 0.7) {
          out = FlutterStandardTypedData(bytes: jpg)
        }
        DispatchQueue.main.async { result(out) }
      }
    case "stop":
      MelyqonmobileStop()
      result(nil)
    default:
      result(FlutterMethodNotImplemented)
    }
  }
}
