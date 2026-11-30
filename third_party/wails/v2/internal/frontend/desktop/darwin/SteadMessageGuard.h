// Stead patch, not upstream (third_party/wails/STEAD-PATCHES.md).
// Script-message handlers registered by Wails are reachable from every frame,
// including sandboxed board iframes. Accept only string bodies from the main
// frame before anything reads the body.
#ifndef SteadMessageGuard_h
#define SteadMessageGuard_h

#import <WebKit/WebKit.h>

static inline BOOL SteadAcceptScriptMessage(WKScriptMessage *message) {
    return message.frameInfo.isMainFrame && [message.body isKindOfClass:[NSString class]];
}

#endif
