#import <AppKit/AppKit.h>
#import <WebKit/WebKit.h>
#include <stdint.h>

#include "_cgo_export.h"

// Manual retain/release (cgo compiles without ARC).
// All AppKit/WebKit objects and maps below are touched strictly on the main thread.

static const NSUInteger kMaxBoardMediaBodyBytes = (20u << 20) + 1u;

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

@interface SteadBoardWindowController : NSObject <NSWindowDelegate, WKScriptMessageHandler, WKURLSchemeHandler, WKNavigationDelegate, WKUIDelegate>
@property (nonatomic, assign) uint64_t winID;
@property (nonatomic, assign) BOOL closing;
@property (nonatomic, assign) BOOL observingTitle;
@property (nonatomic, retain) SteadBoardNSWindow *window;
@property (nonatomic, retain) WKWebView *webView;
@property (nonatomic, retain) NSMutableSet<NSNumber *> *taskIDs;
@end

static NSMutableDictionary<NSNumber *, SteadBoardWindowController *> *boardWindows = nil;
static NSMutableDictionary<NSNumber *, id<WKURLSchemeTask>> *activeSchemeTasks = nil;
static uint64_t nextSchemeTaskID = 0;
static NSPoint nextCascadePoint = {0, 0};

static void ensureMaps(void) {
	if (boardWindows == nil) {
		boardWindows = [[NSMutableDictionary alloc] init];
	}
	if (activeSchemeTasks == nil) {
		activeSchemeTasks = [[NSMutableDictionary alloc] init];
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
	[_taskIDs release];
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

- (void)userContentController:(WKUserContentController *)userContentController
      didReceiveScriptMessage:(WKScriptMessage *)message {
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

- (void)webView:(WKWebView *)webView startURLSchemeTask:(id<WKURLSchemeTask>)urlSchemeTask {
	if (self.closing) {
		return;
	}
	ensureMaps();
	uint64_t tid = ++nextSchemeTaskID;
	NSNumber *key = @(tid);
	activeSchemeTasks[key] = urlSchemeTask;
	[self.taskIDs addObject:key];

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

- (void)webView:(WKWebView *)webView stopURLSchemeTask:(id<WKURLSchemeTask>)urlSchemeTask {
	if (activeSchemeTasks == nil) {
		return;
	}
	NSNumber *found = nil;
	for (NSNumber *key in self.taskIDs) {
		if (activeSchemeTasks[key] == urlSchemeTask) {
			found = key;
			break;
		}
	}
	if (found != nil) {
		[activeSchemeTasks removeObjectForKey:found];
		[self.taskIDs removeObject:found];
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
	[panel beginSheetModalForWindow:webView.window completionHandler:^(NSInteger result) {
		completionHandler(result == NSModalResponseOK ? panel.URLs : nil);
	}];
}

- (void)windowWillClose:(NSNotification *)notification {
	if (self.closing) {
		return;
	}
	self.closing = YES;
	if (activeSchemeTasks != nil) {
		for (NSNumber *key in self.taskIDs) {
			[activeSchemeTasks removeObjectForKey:key];
		}
		[self.taskIDs removeAllObjects];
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
	self.window.delegate = nil;
	uint64_t wid = self.winID;
	// Keep controller + NSWindow alive past NSWindow's own -close/-performClose:.
	SteadBoardWindowController *keepAlive = [self retain];
	[boardWindows removeObjectForKey:@(wid)];
	dispatch_async(dispatch_get_main_queue(), ^{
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
			ctrl.taskIDs = [NSMutableSet set];

			WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
			cfg.websiteDataStore = [WKWebsiteDataStore nonPersistentDataStore];
			if (@available(macOS 26.0, *)) {
				cfg.suppressesIncrementalRendering = NO;
			}
			cfg.mediaTypesRequiringUserActionForPlayback = WKAudiovisualMediaTypeNone;
			[cfg setURLSchemeHandler:ctrl forURLScheme:@"stead-board"];

			WKUserContentController *ucc = [[WKUserContentController alloc] init];
			NSString *initSrc = [NSString stringWithFormat:@"window.__steadInitialPrefs = %@;", prefsStr];
			WKUserScript *initScript = [[WKUserScript alloc] initWithSource:initSrc
			                                                  injectionTime:WKUserScriptInjectionTimeAtDocumentStart
			                                               forMainFrameOnly:YES];
			[ucc addUserScript:initScript];
			[initScript release];
			[ucc addScriptMessageHandler:ctrl name:@"external"];
			cfg.userContentController = ucc;
			[ucc release];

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

void steadBoardWindowEvalJS(uint64_t winID, const char *scriptC) {
	NSString *script = [[NSString alloc] initWithUTF8String:scriptC];
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			SteadBoardWindowController *ctrl = boardWindows[@(winID)];
			if (ctrl != nil && !ctrl.closing && ctrl.webView != nil) {
				NSString *prefix = @"window.__steadBoardPrefs&&window.__steadBoardPrefs(";
				if ([script hasPrefix:prefix] && [script hasSuffix:@");"]) {
					NSString *json = [script substringWithRange:NSMakeRange(prefix.length, script.length - prefix.length - 2)];
					applyWindowAppearance(ctrl.window, json);
				}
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

void steadBoardWindowSchemeRespond(uint64_t taskID, int status, const char *headersC, const void *body, int bodyLen) {
	NSString *headersJSON = [[NSString alloc] initWithUTF8String:headersC];
	NSData *respData = (body != nil && bodyLen > 0) ? [[NSData alloc] initWithBytes:body length:(NSUInteger)bodyLen] : [[NSData alloc] init];
	dispatch_async(dispatch_get_main_queue(), ^{
		@autoreleasepool {
			NSNumber *key = @(taskID);
			id<WKURLSchemeTask> task = [[activeSchemeTasks objectForKey:key] retain];
			if (task != nil) {
				[activeSchemeTasks removeObjectForKey:key];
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
		[headersJSON release];
		[respData release];
	});
}
