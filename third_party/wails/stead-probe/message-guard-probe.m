// Offscreen WKWebView probe for the Stead patch of the Wails script-message
// handler (third_party/wails/STEAD-PATCHES.md). It registers a handler named
// "external" that does what WailsContext.m does with a message, guarded by
// the vendored SteadAcceptScriptMessage, and loads a page whose main frame and
// nested sandboxed frames post strings and objects. With --unguarded the guard
// is skipped: the object body then reaches -isEqualToString: and the process
// dies with NSInvalidArgumentException, as an unpatched Wails would.
//
//   clang -fobjc-arc -framework Cocoa -framework WebKit -o /tmp/stead-guard-probe message-guard-probe.m
//   /tmp/stead-guard-probe; echo exit=$?            # expect exit 0, "accepted main-string", drops for the rest
//   /tmp/stead-guard-probe --unguarded; echo exit=$? # expect a crash (nonzero exit)
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#import "../v2/internal/frontend/desktop/darwin/SteadMessageGuard.h"

static BOOL guarded = YES;

@interface Handler : NSObject <WKScriptMessageHandler>
@end

@implementation Handler
- (void)userContentController:(WKUserContentController *)controller didReceiveScriptMessage:(WKScriptMessage *)message {
    if (guarded && !SteadAcceptScriptMessage(message)) {
        printf("dropped main=%d class=%s\n", message.frameInfo.isMainFrame, [NSStringFromClass([message.body class]) UTF8String]);
        fflush(stdout);
        return;
    }
    NSString *m = message.body; // WailsContext.m reads the body as a string
    if ([m isEqualToString:@"drag"]) {
        return;
    }
    printf("accepted %s main=%d\n", [m UTF8String], message.frameInfo.isMainFrame);
    fflush(stdout);
    if ([m isEqualToString:@"done"]) {
        exit(0);
    }
}
@end

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        guarded = !(argc > 1 && strcmp(argv[1], "--unguarded") == 0);
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyProhibited];
        WKWebViewConfiguration *config = [WKWebViewConfiguration new];
        [config.userContentController addScriptMessageHandler:[Handler new] name:@"external"];
        WKWebView *view = [[WKWebView alloc] initWithFrame:NSMakeRect(0, 0, 400, 300) configuration:config];
        NSString *child = @"<script>webkit.messageHandlers.external.postMessage({evil:1});webkit.messageHandlers.external.postMessage('child-string');</script>";
        NSString *html = [NSString stringWithFormat:
            @"<body><script>const h = webkit.messageHandlers.external;"
             "h.postMessage('main-string'); h.postMessage({main:1}); h.postMessage(42);</script>"
             "<iframe sandbox=\"allow-scripts\" srcdoc=\"%@\"></iframe>"
             "<div id=d></div><script>"
             "document.getElementById('d').attachShadow({mode:'closed'}).innerHTML = '<iframe sandbox=allow-scripts srcdoc=\\\"<script>webkit.messageHandlers.external.postMessage([1])</scr' + 'ipt>\\\"></iframe>';"
             "setTimeout(() => h.postMessage('done'), 1500);</script></body>",
            [child stringByReplacingOccurrencesOfString:@"\"" withString:@"&quot;"]];
        [view loadHTMLString:html baseURL:[NSURL URLWithString:@"https://probe.invalid/"]];
        [NSTimer scheduledTimerWithTimeInterval:10 repeats:NO block:^(NSTimer *t) { printf("timeout\n"); exit(3); }];
        [NSApp run];
    }
    return 0;
}
