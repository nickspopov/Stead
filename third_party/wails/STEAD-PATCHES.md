# Vendored Wails v2.17.1 with one Stead patch

`v2/` is github.com/wailsapp/wails/v2 v2.17.1 (MIT, `v2/LICENSE`), reduced to the packages
`desktop/` builds on darwin, linux and windows (what `go mod tidy` and `wails build` need; no
CLI under `cmd/`, no tests). `desktop/go.mod` points at it with
`replace github.com/wailsapp/wails/v2 => ../third_party/wails/v2`. The Wails CLI used for
`wails build` stays the stock v2.17.1 toolchain.

## Patch: script messages only from the main frame, only strings

Files: `v2/internal/frontend/desktop/darwin/SteadMessageGuard.h` (new) and
`v2/internal/frontend/desktop/darwin/WailsContext.m`. The patch imports the header and adds an
early return as the first statement of
`-userContentController:didReceiveScriptMessage:`:

```objc
if (!SteadAcceptScriptMessage(message)) { // message.frameInfo.isMainFrame && body is NSString
    return;
}
```

Why: the desktop app renders Stead-written HTML boards in sandboxed iframes. WKWebView exposes
the `external` handler to every frame, and Wails reads `message.body` as an NSString
(`isEqualToString:`, `UTF8String`) before it checks `frameInfo.isMainFrame`. A subframe that
posts an object terminates the app with `NSInvalidArgumentException` (unrecognized selector).
Upstream Wails drops non-main-frame binding messages only later, in Go (`frontend.go`).

Probe: `stead-probe/message-guard-probe.m` (build and run lines in its header). It links the
vendored guard into an offscreen WKWebView with the same body handling. Guarded run: exit 0;
the main-frame string is accepted, and every other message is dropped: main-frame
object/number, a nested sandboxed frame's object and string, and a frame inside a closed shadow
root. `--unguarded` run: exit 134 (uncaught NSInvalidArgumentException).

To update Wails: re-copy the same package set from the new release, reapply this patch (or drop
it once upstream checks the frame and the body type first), and rerun the probe and `wails build`.

## Upstream issue text (to file at github.com/wailsapp/wails)

**macOS: script message handler reads `message.body` as NSString before checking the frame;
an object posted from any iframe crashes the app**

Wails v2.17.1, `internal/frontend/desktop/darwin/WailsContext.m`,
`userContentController:didReceiveScriptMessage:`. `addScriptMessageHandler:name:@"external"`
exposes `window.webkit.messageHandlers.external` to every frame, including cross-origin and
sandboxed iframes. The handler assigns `message.body` to an `NSString *` and calls
`isEqualToString:` and `UTF8String` on it. Then it passes `frameInfo.isMainFrame` to Go, which
drops non-main-frame binding messages. Any frame can post a non-string, for example
`webkit.messageHandlers.external.postMessage({})` from an iframe. That raises
`-[__NSDictionaryM isEqualToString:]: unrecognized selector` and terminates the app.

Expected: return early unless `message.frameInfo.isMainFrame` and
`[message.body isKindOfClass:[NSString class]]`. Subframes have no legitimate use of the
handler. A string `"drag"` from a subframe currently also starts a window drag.

Suggested fix (4 lines): at the top of the method,
`if (!message.frameInfo.isMainFrame || ![message.body isKindOfClass:[NSString class]]) return;`.
