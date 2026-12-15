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
    case "stop":
      MelyqonmobileStop()
      result(nil)
    default:
      result(FlutterMethodNotImplemented)
    }
  }
}
