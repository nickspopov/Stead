package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>

static void disableTextSubstitutions(void) {
	NSUserDefaults *defaults = [NSUserDefaults standardUserDefaults];
	[defaults setBool:NO forKey:@"NSAutomaticDashSubstitutionEnabled"];
	[defaults setBool:NO forKey:@"NSAutomaticTextReplacementEnabled"];
	[defaults setBool:NO forKey:@"NSAutomaticSpellingCorrectionEnabled"];
	[defaults setBool:NO forKey:@"NSAutomaticQuoteSubstitutionEnabled"];
}
*/
import "C"

// init runs before the window exists, so the WKWebView text views start with
// smart dashes, quotes, text replacement and spelling correction off.
func init() {
	C.disableTextSubstitutions()
}
