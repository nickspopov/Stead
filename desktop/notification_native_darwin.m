#import <AppKit/AppKit.h>
#import <UserNotifications/UserNotifications.h>

#include "_cgo_export.h"

// wails build compiles cgo with -mmacosx-version-min=10.13, below the
// UserNotifications APIs used here, so they sit behind availability checks.
// The linked binary itself requires macOS 11.

API_AVAILABLE(macos(11.0))
@interface SteadNotificationDelegate : NSObject <UNUserNotificationCenterDelegate>
@end

// The notification center holds its delegate weakly.
static id steadNotificationDelegate;

@implementation SteadNotificationDelegate

- (void)userNotificationCenter:(UNUserNotificationCenter *)center
       willPresentNotification:(UNNotification *)notification
         withCompletionHandler:(void (^)(UNNotificationPresentationOptions))completionHandler {
	completionHandler(UNNotificationPresentationOptionBanner | UNNotificationPresentationOptionList);
}

- (void)userNotificationCenter:(UNUserNotificationCenter *)center
didReceiveNotificationResponse:(UNNotificationResponse *)response
         withCompletionHandler:(void (^)(void))completionHandler {
	if ([response.actionIdentifier isEqualToString:UNNotificationDefaultActionIdentifier]) {
		NSString *token = [response.notification.request.identifier copy];
		dispatch_async(dispatch_get_main_queue(), ^{
			[NSApp unhide:nil];
			for (NSWindow *window in [NSApp windows]) {
				if (![window canBecomeMainWindow]) {
					continue;
				}
				if ([window isMiniaturized]) {
					[window deminiaturize:nil];
				}
				[window makeKeyAndOrderFront:nil];
			}
			if (@available(macOS 14.0, *)) {
				[NSApp activate];
			} else {
				[NSApp activateIgnoringOtherApps:YES];
			}
			steadNotificationClicked((char *)[token UTF8String]);
			[token release];
		});
	}
	completionHandler();
}

@end

// Without a bundle identifier (go test, a bare binary) UNUserNotificationCenter
// raises, so nothing below touches it unless installation found one.
static BOOL available(void) {
	return steadNotificationDelegate != nil;
}

void steadInstallNotifications(void) {
	if (@available(macOS 11.0, *)) {
		@autoreleasepool {
			if ([[NSBundle mainBundle] bundleIdentifier] == nil) {
				return;
			}
			steadNotificationDelegate = [[SteadNotificationDelegate alloc] init];
			[UNUserNotificationCenter currentNotificationCenter].delegate = steadNotificationDelegate;
		}
	}
}

API_AVAILABLE(macos(11.0))
static const char *permission(BOOL request) {
	UNUserNotificationCenter *center = [UNUserNotificationCenter currentNotificationCenter];
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	__block BOOL failed = NO;
	if (request) {
		[center requestAuthorizationWithOptions:UNAuthorizationOptionAlert
		                      completionHandler:^(BOOL granted, NSError *error) {
			failed = error != nil;
			dispatch_semaphore_signal(done);
		}];
		dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
	}
	__block NSInteger status = -1;
	[center getNotificationSettingsWithCompletionHandler:^(UNNotificationSettings *settings) {
		if (settings != nil) {
			status = settings.authorizationStatus;
		}
		dispatch_semaphore_signal(done);
	}];
	dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
	dispatch_release(done);
	switch (status) {
	case UNAuthorizationStatusNotDetermined:
		return failed ? "unavailable" : "off";
	case UNAuthorizationStatusDenied:
		return "denied";
	case UNAuthorizationStatusAuthorized:
	case UNAuthorizationStatusProvisional:
		return "authorized";
	default:
		return "unavailable";
	}
}

// Blocks until the notification center answers; never call it on the main thread.
const char *steadNotificationPermission(int request) {
	if (@available(macOS 11.0, *)) {
		if (available()) {
			@autoreleasepool {
				return permission(request != 0);
			}
		}
	}
	return "unavailable";
}

// The owner is reading when Stead is the active app and its main window is
// key, on screen and not minimized.
static BOOL ownerReading(void) {
	NSWindow *window = [NSApp mainWindow];
	return [NSApp isActive] && window != nil && [window isKeyWindow] && [window isVisible] &&
	       ![window isMiniaturized] && ([window occlusionState] & NSWindowOcclusionStateVisible);
}

API_AVAILABLE(macos(11.0))
static void post(NSString *token, NSString *title, NSString *body, BOOL reading) {
	UNMutableNotificationContent *content = [[UNMutableNotificationContent alloc] init];
	content.title = title;
	content.body = body;
	UNNotificationRequest *request = [UNNotificationRequest requestWithIdentifier:token content:content trigger:nil];
	[content release];
	dispatch_async(dispatch_get_main_queue(), ^{
		if (reading && ownerReading()) {
			return;
		}
		[[UNUserNotificationCenter currentNotificationCenter] addNotificationRequest:request
		                                                       withCompletionHandler:^(NSError *error) {
			if (error != nil) {
				steadNotificationFailed();
			}
		}];
	});
}

void steadPostNotification(const char *token, const char *title, const char *body, int reading) {
	if (@available(macOS 11.0, *)) {
		if (available()) {
			@autoreleasepool {
				post([NSString stringWithUTF8String:token], [NSString stringWithUTF8String:title],
				     [NSString stringWithUTF8String:body], reading != 0);
			}
			return;
		}
	}
	steadNotificationFailed();
}
