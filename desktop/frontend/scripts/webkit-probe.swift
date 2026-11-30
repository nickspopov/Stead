// WebKit engine for scripts/preview.mjs (--engine webkit): a WKWebView in an offscreen borderless window,
// driven by JSON lines on stdin, one JSON line per reply on stdout. The app never activates (policy
// .prohibited) and the window sits off every screen; ProbeWindow reports itself key so WebKit treats the
// page as focused and native key events reach the focused textarea.
//   build: swiftc -O scripts/webkit-probe.swift -o /tmp/webkit-probe   (preview.mjs does this itself)
//   requests: {"id":1,"op":"load","url":"http://…"}           {"id":2,"op":"eval","js":"expression"}  → {"id":2,"json":"…"}
//             {"id":3,"op":"key","key":"a|Enter|Backspace|Space","shift":true,"meta":false}
//             {"id":4,"op":"wheel","x":720,"y":400,"dy":-100} (page px; dy < 0 scrolls up)
//             {"id":5,"op":"resize","width":1440,"height":900}  {"id":6,"op":"theme","dark":true}
//             {"id":7,"op":"snapshot","path":"/tmp/x.png"}       {"id":8,"op":"quit"}
//   events:   {"event":"host","payload":"…"} for window.__previewHost(payload) (page exceptions arrive as op "exception"),
//             {"event":"error","message":"…"}

import AppKit
import WebKit

final class ProbeWindow: NSWindow {
    override var canBecomeKey: Bool { true }
    override var isKeyWindow: Bool { true }
}

struct Request: Decodable {
    let id: Int
    let op: String
    var url: String?
    var js: String?
    var key: String?
    var shift: Bool?
    var meta: Bool?
    var x: Double?
    var y: Double?
    var dy: Double?
    var width: Double?
    var height: Double?
    var dark: Bool?
    var path: String?
}

func emit(_ object: [String: Any]) {
    let data = try! JSONSerialization.data(withJSONObject: object)
    FileHandle.standardOutput.write(data + Data([10]))
}

// US-layout virtual key codes (Events.h) for the keys the probes type.
let keyCodes: [String: UInt16] = [
    "a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12, "w": 13, "e": 14,
    "r": 15, "y": 16, "t": 17, "o": 31, "u": 32, "i": 34, "p": 35, "l": 37, "j": 38, "k": 40, "n": 45, "m": 46,
    "Space": 49, "Enter": 36, "Backspace": 51,
]

final class Host: NSObject, WKScriptMessageHandler, WKNavigationDelegate {
    let window: ProbeWindow
    let web: WKWebView

    override init() {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        let bridge = """
            window.__previewHost = (payload) => window.webkit.messageHandlers.previewHost.postMessage(String(payload));
            const report = (e) => window.__previewHost(JSON.stringify({ op: "exception", message: String(e?.stack ?? e) }));
            addEventListener("error", (e) => report(e.error ?? e.message));
            addEventListener("unhandledrejection", (e) => report(e.reason));
            """
        config.userContentController.addUserScript(WKUserScript(source: bridge, injectionTime: .atDocumentStart, forMainFrameOnly: true))
        let frame = NSRect(x: -30000, y: -30000, width: 1440, height: 900)
        window = ProbeWindow(contentRect: frame, styleMask: .borderless, backing: .buffered, defer: false)
        web = WKWebView(frame: NSRect(origin: .zero, size: frame.size), configuration: config)
        super.init()
        config.userContentController.add(self, name: "previewHost")
        web.navigationDelegate = self
        web.autoresizingMask = [.width, .height]
        // An offscreen window counts as occluded, and WebKit would stop rendering and requestAnimationFrame.
        web.perform(Selector(("_setWindowOcclusionDetectionEnabled:")), with: false)
        window.contentView = web
        window.isReleasedWhenClosed = false
        window.orderFrontRegardless()
        window.makeFirstResponder(web)
    }

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
        emit(["event": "host", "payload": message.body as? String ?? ""])
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        emit(["event": "error", "message": error.localizedDescription])
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        emit(["event": "error", "message": error.localizedDescription])
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        emit(["event": "error", "message": "WebContent process terminated"])
    }

    func handle(_ r: Request) {
        let ok = { (extra: [String: Any]) in emit(["id": r.id].merging(extra) { a, _ in a }) }
        let fail = { (message: String) in emit(["id": r.id, "error": message]) }
        switch r.op {
        case "load":
            web.load(URLRequest(url: URL(string: r.url!)!))
            ok([:])
        case "eval":
            // The function body bypasses the page CSP (script-src 'self' forbids eval inside the page).
            web.callAsyncJavaScript("return JSON.stringify(await (\n\(r.js!)\n)) ?? null", arguments: [:], in: nil, in: .page) { result in
                switch result {
                case .success(let value): ok(["json": value as? String ?? "null"])
                case .failure(let error):
                    let info = (error as NSError).userInfo
                    fail("\(info["WKJavaScriptExceptionMessage"] ?? error.localizedDescription)")
                }
            }
        case "key":
            guard let code = keyCodes[r.key!] else { return fail("unknown key \(r.key!)") }
            var flags: NSEvent.ModifierFlags = []
            if r.shift == true { flags.insert(.shift) }
            if r.meta == true { flags.insert(.command) }
            let base = r.key == "Enter" ? "\r" : r.key == "Backspace" ? "\u{7f}" : r.key == "Space" ? " " : r.key!
            let chars = r.shift == true ? base.uppercased() : base
            window.makeFirstResponder(web)
            for type in [NSEvent.EventType.keyDown, .keyUp] {
                let event = NSEvent.keyEvent(with: type, location: .zero, modifierFlags: flags, timestamp: ProcessInfo.processInfo.systemUptime,
                                             windowNumber: window.windowNumber, context: nil, characters: chars,
                                             charactersIgnoringModifiers: base, isARepeat: false, keyCode: code)!
                window.sendEvent(event)
            }
            ok([:])
        case "wheel":
            // A synthesized scroll event has no window, so its locationInWindow is its screen location; WebKit
            // reads it as window coordinates, so the screen location is set to the point inside the window.
            let primary = NSScreen.screens.first?.frame.height ?? 0
            let cg = CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: Int32(-r.dy!), wheel2: 0, wheel3: 0)!
            cg.location = CGPoint(x: r.x!, y: primary - (web.bounds.height - r.y!))
            web.scrollWheel(with: NSEvent(cgEvent: cg)!)
            ok([:])
        case "resize":
            window.setContentSize(NSSize(width: r.width!, height: r.height!))
            ok([:])
        case "theme":
            web.appearance = NSAppearance(named: r.dark == true ? .darkAqua : .aqua)
            ok([:])
        case "snapshot":
            web.takeSnapshot(with: nil) { image, error in
                guard let image, let tiff = image.tiffRepresentation, let png = NSBitmapImageRep(data: tiff)?.representation(using: .png, properties: [:]) else {
                    return fail(error?.localizedDescription ?? "snapshot failed")
                }
                do {
                    try png.write(to: URL(fileURLWithPath: r.path!))
                    ok([:])
                } catch {
                    fail(error.localizedDescription)
                }
            }
        case "quit":
            ok([:])
            exit(0)
        default:
            fail("unknown op \(r.op)")
        }
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.prohibited)
let host = Host()
Thread {
    while let line = readLine() {
        DispatchQueue.main.async {
            do {
                host.handle(try JSONDecoder().decode(Request.self, from: Data(line.utf8)))
            } catch {
                emit(["event": "error", "message": "bad request: \(error)"])
            }
        }
    }
    exit(0)
}.start()
app.run()
