#import <AppKit/AppKit.h>
#import <WebKit/WebKit.h>
#include <stdint.h>

#include "_cgo_export.h"

// Manual retain/release (cgo compiles without ARC).
// All AppKit/WebKit objects and maps below are touched strictly on the main thread.

static const NSUInteger kMaxBoardMediaBodyBytes = (20u << 20) + 1u;

@class SteadBoardWindowController;

// Weak proxy breaks WKWebView -> WKWebViewConfiguration -> URLSchemeHandler/ScriptMessageHandler -> controller -> WKWebView.
@interface SteadWeakProxy : NSObject <WKURLSchemeHandler, WKScriptMessageHandler>
@property (nonatomic, assign) SteadBoardWindowController *target;
@end

@interface SteadBoardNSWindow : NSWindow
@end

@implementation SteadBoardNSWindow
- (BOOL)performKeyEquivalent:(NSEvent *)event {
	NSEventModifierFlags flags = [event modifierFlags] & NSEventModifierFlagDeviceIndependentFlagsMask;
	if (flags == NSEventModifierFlagCommand &&
	    [[[event charactersIgnoringModifiers] lowercaseString] isEqualToString:@"w"]) {
		[self performClose:nil];
		return YES;
	}
	return [super performKeyEquivalent:event];
}
@end

@interface SteadBoardWindowController : NSObject <NSWindowDelegate, WKNavigationDelegate, WKUIDelegate>
@property (nonatomic, assign) uint64_t winID;
@property (nonatomic, assign) BOOL closing;
@property (nonatomic, assign) BOOL flushedOnClose;
@property (nonatomic, assign) BOOL observingTitle;
@property (nonatomic, retain) SteadWeakProxy *proxy;
@property (nonatomic, retain) SteadBoardNSWindow *window;
@property (nonatomic, retain) WKWebView *webView;
@property (nonatomic, retain) NSOpenPanel *openPanel;
@property (nonatomic, retain) NSMutableDictionary<NSNumber *, id<WKURLSchemeTask>> *tasks;
- (void)handleScriptMessage:(WKScriptMessage *)message;
- (void)startSchemeTask:(id<WKURLSchemeTask>)urlSchemeTask;
- (void)stopSchemeTask:(id<WKURLSchemeTask>)urlSchemeTask;
@end

@implementation SteadWeakProxy
- (void)userContentController:(WKUserContentController *)c didReceiveScriptMessage:(WKScriptMessage *)message {
	[self.target handleScriptMessage:message];
}
- (void)webView:(WKWebView *)webView startURLSchemeTask:(id<WKURLSchemeTask>)task {
	[self.target startSchemeTask:task];
}
- (void)webView:(WKWebView *)webView stopURLSchemeTask:(id<WKURLSchemeTask>)task {
	[self.target stopSchemeTask:task];
}
@end

static NSMutableDictionary<NSNumber *, SteadBoardWindowController *> *boardWindows = nil;
static uint64_t nextSchemeTaskID = 0;
static NSPoint nextCascadePoint = {0, 0};

static void ensureMaps(void) {
	if (boardWindows == nil) {
		boardWindows = [[NSMutableDictionary alloc] init];
	}
}

static void applyWindowAppearance(NSWindow *win, NSString *prefsJSON) {
	if (win == nil || prefsJSON == nil) {
		return;
	}
	NSData *d = [prefsJSON dataUsingEncoding:NSUTF8StringEncoding];
	NSDictionary *obj = [NSJSONSerialization JSONObjectWithData:d options:0 error:nil];
	if (![obj isKindOfClass:[NSDictionary class]]) {
		return;
	}
	NSString *ap = obj[@"appearance"];
	if ([ap isEqualToString:@"dark"]) {
		[win setAppearance:[NSAppearance appearanceNamed:NSAppearanceNameDarkAqua]];
	} else if ([ap isEqualToString:@"light"]) {
		[win setAppearance:[NSAppearance appearanceNamed:NSAppearanceNameAqua]];
	} else {
		[win setAppearance:nil];
	}
}

static NSData *readRequestBody(NSURLRequest *req) {
	if (req.HTTPBody != nil) {
		NSData *b = req.HTTPBody;
		if (b.length > kMaxBoardMediaBodyBytes) {
			return [b subdataWithRange:NSMakeRange(0, kMaxBoardMediaBodyBytes)];
		}
		return b;
	}
	NSInputStream *stream = req.HTTPBodyStream;
	if (stream == nil) {
		return nil;
	}
	[stream open];
	NSMutableData *out = [NSMutableData data];
	uint8_t buf[32768];
	while (out.length < kMaxBoardMediaBodyBytes) {
		NSUInteger want = MIN((NSUInteger)sizeof(buf), kMaxBoardMediaBodyBytes - out.length);
		NSInteger n = [stream read:buf maxLength:want];
		if (n <= 0) {
			break;
		}
		[out appendBytes:buf length:(NSUInteger)n];
	}
	[stream close];
	return out;
}

@implementation SteadBoardWindowController

- (void)dealloc {
	[_tasks release];
	[_openPanel release];
	[_proxy release];
	[_webView release];
	[_window release];
	[super dealloc];
}

- (void)observeValueForKeyPath:(NSString *)keyPath
                      ofObject:(id)object
                        change:(NSDictionary<NSKeyValueChangeKey, id> *)change
                       context:(void *)context {
	if ([keyPath isEqualToString:@"title"] && object == self.webView && !self.closing) {
		NSString *t = self.webView.title;
		if (t != nil && t.length > 0) {
			[self.window setTitle:t];
		}
	}
}

- (void)handleScriptMessage:(WKScriptMessage *)message {
	if (self.closing) {
		return;
	}
	// Drop subframe and non-string messages before touching the body.
	if (!message.frameInfo.isMainFrame || ![message.body isKindOfClass:[NSString class]]) {
		return;
	}
	NSURL *url = message.frameInfo.request.URL;
	if (url == nil || ![url.scheme isEqualToString:@"stead-board"] || ![url.host isEqualToString:@"board"]) {
		return;
	}
	NSString *body = (NSString *)message.body;
	steadBoardWindowRPC(self.winID, (char *)[body UTF8String]);
}

- (void)startSchemeTask:(id<WKURLSchemeTask>)urlSchemeTask {
	if (self.closing) {
		return;
	}
	uint64_t tid = ++nextSchemeTaskID;
	self.tasks[@(tid)] = urlSchemeTask;

	NSURLRequest *req = urlSchemeTask.request;
	NSString *method = req.HTTPMethod ?: @"GET";
	NSString *urlStr = req.URL.absoluteString ?: @"";
	NSData *body = readRequestBody(req);
	steadBoardWindowSchemeRequest(
		self.winID,
		tid,
		(char *)[method UTF8String],
		(char *)[urlStr UTF8String],
		(void *)(body != nil ? body.bytes : NULL),
		(int)(body != nil ? body.length : 0)
	);
}

- (void)stopSchemeTask:(id<WKURLSchemeTask>)urlSchemeTask {
	NSNumber *found = nil;
	for (NSNumber *key in self.tasks) {
		if (self.tasks[key] == urlSchemeTask) {
			found = key;
			break;
		}
	}
	if (found != nil) {
		[self.tasks removeObjectForKey:found];
	}
}

- (void)webView:(WKWebView *)webView
decidePolicyForNavigationAction:(WKNavigationAction *)navigationAction
decisionHandler:(void (^)(WKNavigationActionPolicy))decisionHandler {
	NSURL *url = navigationAction.request.URL;
	if (url != nil && [url.scheme isEqualToString:@"stead-board"] && [url.host isEqualToString:@"board"]) {
		decisionHandler(WKNavigationActionPolicyAllow);
		return;
	}
	decisionHandler(WKNavigationActionPolicyCancel);
}

- (void)webViewWebContentProcessDidTerminate:(WKWebView *)webView {
	if (!self.closing && webView != nil) {
		[webView reload];
	}
}

- (void)webView:(WKWebView *)webView
runOpenPanelWithParameters:(WKOpenPanelParameters *)parameters
initiatedByFrame:(WKFrameInfo *)frame
completionHandler:(void (^)(NSArray<NSURL *> *URLs))completionHandler {
	if (self.closing || webView.window == nil) {
		completionHandler(nil);
		return;
	}
	NSOpenPanel *panel = [NSOpenPanel openPanel];
	panel.allowsMultipleSelection = parameters.allowsMultipleSelection;
	if (@available(macOS 10.14, *)) {
		panel.canChooseDirectories = parameters.allowsDirectories;
	}
	self.openPanel = panel;
	uint64_t wid = self.winID;
	[panel beginSheetModalForWindow:webView.window completionHandler:^(NSInteger result) {
		SteadBoardWindowController *ctrl = boardWindows[@(wid)];
		if (ctrl != nil && ctrl.openPanel == panel) {
			ctrl.openPanel = nil;
		}
		completionHandler(result == NSModalResponseOK ? panel.URLs : nil);
	}];
}

- (BOOL)windowShouldClose:(NSWindow *)sender {
	if (self.closing || self.webView == nil) {
		return YES;
	}
	if (self.flushedOnClose) {
		// Drain already in flight; only its completion or the bounded fallback closes.
		return NO;
	}
	// Drain the board frame and flush any pending state before detaching the bridge.
	self.flushedOnClose = YES;
	uint64_t wid = self.winID;
	void (^finishClose)(void) = ^{
		SteadBoardWindowController *ctrl = boardWindows[@(wid)];
		if (ctrl != nil && !ctrl.closing && ctrl.window != nil) {
			[ctrl.window close];
		}
	};
	if (@available(macOS 11.0, *)) {
		[self.webView callAsyncJavaScript:@"if (window.__steadFlushBoardState) await window.__steadFlushBoardState();"
		                        arguments:nil
		                          inFrame:nil
		                   inContentWorld:[WKContentWorld pageWorld]
		                completionHandler:^(id res, NSError *err) {
			finishClose();
		}];
	} else {
		[self.webView evaluateJavaScript:@"window.__steadFlushBoardState&&window.__steadFlushBoardState();"
		               completionHandler:^(id res, NSError *err) {
			finishClose();
		}];
	}
	// Bounded fallback so an untrusted or wedged board cannot hold close open.
	dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 150 * NSEC_PER_MSEC), dispatch_get_main_queue(), finishClose);
	return NO;
}

- (void)windowWillClose:(NSNotification *)notification {
	if (self.closing) {
		return;
	}
	self.closing = YES;
	if (self.openPanel != nil && self.window != nil) {
		NSOpenPanel *panel = [self.openPanel retain];
		self.openPanel = nil;
		[self.window endSheet:panel returnCode:NSModalResponseCancel];
		[panel release];
	}
	[self.tasks removeAllObjects];
	if (self.proxy != nil) {
		self.proxy.target = nil;
	}
	if (self.observingTitle && self.webView != nil) {
		[self.webView removeObserver:self forKeyPath:@"title"];
		self.observingTitle = NO;
	}
	if (self.webView != nil) {
		[self.webView stopLoading];
		self.webView.navigationDelegate = nil;
		self.webView.UIDelegate = nil;
		[self.webView.configuration.userContentController removeScriptMessageHandlerForName:@"external"];
	}
	if (self.window != nil) {
		[self.window setContentView:nil];
		self.window.delegate = nil;
	}
	uint64_t wid = self.winID;
	// Keep controller + NSWindow alive past NSWindow's own -close/-performClose:, then release all owned views.
	SteadBoardWindowController *keepAlive = [self retain];
	[boardWindows removeObjectForKey:@(wid)];
	dispatch_async(dispatch_get_main_queue(), ^{
		keepAlive.webView = nil;
		keepAlive.window = nil;
		keepAlive.proxy = nil;
		[keepAlive release];
	});
	steadBoardWindowClosed(wid);
}

@end

static void closeWindowOnMain(uint64_t winID) {
	if (boardWindows == nil) {
		return;
	}
	SteadBoardWindowController *ctrl = [[boardWindows objectForKey:@(winID)] retain];
	if (ctrl != nil) {
		if (!ctrl.closing && ctrl.window != nil) {
			[ctrl.window close];
		}
		[ctrl release];
	}
}

void steadBoardWindowOpen(uint64_t winID, const char *urlC, const char *titleC, const char *prefsC) {
	NSString *urlStr = [[NSString alloc] initWithUTF8String:urlC];
	NSString *titleStr = [[NSString alloc] initWithUTF8String:titleC];
	NSString *prefsStr = [[NSString alloc] initWithUTF8String:prefsC];
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			ensureMaps();
			SteadBoardWindowController *ctrl = [[SteadBoardWindowController alloc] init];
			ctrl.winID = winID;
			ctrl.tasks = [NSMutableDictionary dictionary];
			SteadWeakProxy *proxy = [[SteadWeakProxy alloc] init];
			proxy.target = ctrl;
			ctrl.proxy = proxy;

			WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
			cfg.websiteDataStore = [WKWebsiteDataStore nonPersistentDataStore];
			cfg.mediaTypesRequiringUserActionForPlayback = WKAudiovisualMediaTypeNone;
			[cfg setURLSchemeHandler:proxy forURLScheme:@"stead-board"];

			WKUserContentController *ucc = [[WKUserContentController alloc] init];
			NSString *initSrc = [NSString stringWithFormat:@"window.__steadInitialPrefs = %@;", prefsStr];
			WKUserScript *initScript = [[WKUserScript alloc] initWithSource:initSrc
			                                                  injectionTime:WKUserScriptInjectionTimeAtDocumentStart
			                                               forMainFrameOnly:YES];
			[ucc addUserScript:initScript];
			[initScript release];
			[ucc addScriptMessageHandler:proxy name:@"external"];
			cfg.userContentController = ucc;
			[ucc release];
			[proxy release];

			NSWindowStyleMask mask = NSWindowStyleMaskTitled |
			                         NSWindowStyleMaskClosable |
			                         NSWindowStyleMaskMiniaturizable |
			                         NSWindowStyleMaskResizable;
			SteadBoardNSWindow *win = [[SteadBoardNSWindow alloc] initWithContentRect:NSMakeRect(0, 0, 960, 720)
			                                                                styleMask:mask
			                                                                  backing:NSBackingStoreBuffered
			                                                                    defer:NO];
			[win setReleasedWhenClosed:NO];
			[win setMinSize:NSMakeSize(480, 360)];
			[win setTitle:titleStr];
			[win setBackgroundColor:[NSColor windowBackgroundColor]];
			applyWindowAppearance(win, prefsStr);
			[win setDelegate:ctrl];

			WKWebView *wv = [[WKWebView alloc] initWithFrame:[[win contentView] bounds] configuration:cfg];
			[cfg release];
			[wv setAutoresizingMask:NSViewWidthSizable | NSViewHeightSizable];
			[wv setValue:@NO forKey:@"drawsBackground"];
			[wv setNavigationDelegate:ctrl];
			[wv setUIDelegate:ctrl];
			[wv addObserver:ctrl forKeyPath:@"title" options:NSKeyValueObservingOptionNew context:NULL];
			ctrl.observingTitle = YES;
			[win setContentView:wv];

			ctrl.window = win;
			ctrl.webView = wv;
			[win release];
			[wv release];

			boardWindows[@(winID)] = ctrl;
			[ctrl release];

			if (NSEqualPoints(nextCascadePoint, NSZeroPoint)) {
				[win center];
				nextCascadePoint = [win cascadeTopLeftFromPoint:NSZeroPoint];
			} else {
				nextCascadePoint = [win cascadeTopLeftFromPoint:nextCascadePoint];
			}

			NSURL *u = [NSURL URLWithString:urlStr];
			[ctrl.webView loadRequest:[NSURLRequest requestWithURL:u]];
			[ctrl.window makeKeyAndOrderFront:nil];
		}
		[urlStr release];
		[titleStr release];
		[prefsStr release];
	});
}

void steadBoardWindowFocus(uint64_t winID) {
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			SteadBoardWindowController *ctrl = boardWindows[@(winID)];
			if (ctrl == nil || ctrl.closing || ctrl.window == nil) {
				return;
			}
			if ([ctrl.window isMiniaturized]) {
				[ctrl.window deminiaturize:nil];
			}
			[ctrl.window makeKeyAndOrderFront:nil];
		}
	});
}

void steadBoardWindowSetPrefs(uint64_t winID, const char *prefsC) {
	NSString *prefsStr = [[NSString alloc] initWithUTF8String:prefsC];
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			SteadBoardWindowController *ctrl = boardWindows[@(winID)];
			if (ctrl != nil && !ctrl.closing) {
				applyWindowAppearance(ctrl.window, prefsStr);
				if (ctrl.webView != nil) {
					NSString *js = [NSString stringWithFormat:@"window.__steadBoardPrefs&&window.__steadBoardPrefs(%@);", prefsStr];
					[ctrl.webView evaluateJavaScript:js completionHandler:nil];
				}
			}
		}
		[prefsStr release];
	});
}

void steadBoardWindowSetAlwaysOnTop(uint64_t winID, int on) {
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			SteadBoardWindowController *ctrl = boardWindows[@(winID)];
			if (ctrl != nil && !ctrl.closing && ctrl.window != nil) {
				[ctrl.window setLevel:(on ? NSFloatingWindowLevel : NSNormalWindowLevel)];
			}
		}
	});
}

void steadBoardWindowEvalJS(uint64_t winID, const char *scriptC) {
	NSString *script = [[NSString alloc] initWithUTF8String:scriptC];
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			SteadBoardWindowController *ctrl = boardWindows[@(winID)];
			if (ctrl != nil && !ctrl.closing && ctrl.webView != nil) {
				[ctrl.webView evaluateJavaScript:script completionHandler:nil];
			}
		}
		[script release];
	});
}

void steadBoardWindowClose(uint64_t winID) {
	if ([NSThread isMainThread]) {
		@autoreleasepool {
			closeWindowOnMain(winID);
		}
		return;
	}
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			closeWindowOnMain(winID);
		}
	});
}

void steadBoardWindowSchemeRespond(uint64_t winID, uint64_t taskID, int status, const char *headersC, const void *body, int bodyLen) {
	NSString *headersJSON = [[NSString alloc] initWithUTF8String:headersC];
	NSData *respData = (body != nil && bodyLen > 0) ? [[NSData alloc] initWithBytes:body length:(NSUInteger)bodyLen] : [[NSData alloc] init];
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			SteadBoardWindowController *ctrl = boardWindows[@(winID)];
			if (ctrl != nil && !ctrl.closing) {
				NSNumber *key = @(taskID);
				id<WKURLSchemeTask> task = [[ctrl.tasks objectForKey:key] retain];
				if (task != nil) {
					[ctrl.tasks removeObjectForKey:key];
					NSData *hd = [headersJSON dataUsingEncoding:NSUTF8StringEncoding];
					NSDictionary *hdrs = [NSJSONSerialization JSONObjectWithData:hd options:0 error:nil];
					if (![hdrs isKindOfClass:[NSDictionary class]]) {
						hdrs = @{};
					}
					NSURL *url = task.request.URL;
					NSHTTPURLResponse *resp = [[NSHTTPURLResponse alloc] initWithURL:url
					                                                      statusCode:status
					                                                     HTTPVersion:@"HTTP/1.1"
					                                                    headerFields:hdrs];
					[task didReceiveResponse:resp];
					[resp release];
					if (respData.length > 0) {
						[task didReceiveData:respData];
					}
					[task didFinish];
					[task release];
				}
			}
		}
		[headersJSON release];
		[respData release];
	});
}
