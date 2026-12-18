package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>
#include <stdlib.h>
#include <string.h>

static int steadPreviewsSupported(void) {
	if (@available(macOS 12, *)) return 1;
	return 0;
}

// steadMarkdownPlain returns the visible text of Markdown with U+2029 between
// blocks, or NULL when Foundation cannot parse it. Link and image destinations
// stay in attributes that are never read. Parsing reads only the string: no
// base URL, no fetching. The file is compiled without ARC.
static char *steadMarkdownPlain(const char *raw) {
	@autoreleasepool {
		if (@available(macOS 12, *)) {
			NSString *source = [NSString stringWithUTF8String:raw];
			if (source == nil) {
				return NULL;
			}
			NSAttributedStringMarkdownParsingOptions *options = [NSAttributedStringMarkdownParsingOptions new];
			options.interpretedSyntax = NSAttributedStringMarkdownInterpretedSyntaxFull;
			options.failurePolicy = NSAttributedStringMarkdownParsingFailureReturnError;
			NSError *error = nil;
			NSAttributedString *parsed = [[NSAttributedString alloc] initWithMarkdownString:source options:options baseURL:nil error:&error];
			[options release];
			if (parsed == nil) {
				return NULL;
			}
			NSMutableString *plain = [NSMutableString string];
			__block NSPresentationIntent *block = nil;
			[parsed enumerateAttributesInRange:NSMakeRange(0, parsed.length) options:0 usingBlock:^(NSDictionary<NSAttributedStringKey, id> *attrs, NSRange range, BOOL *stop) {
				NSPresentationIntent *intent = attrs[NSPresentationIntentAttributeName];
				if (plain.length > 0 && ![intent isEqual:block]) {
					[plain appendString:@"\u2029"];
				}
				block = intent;
				[plain appendString:[parsed.string substringWithRange:range]];
			}];
			[parsed release];
			return strdup(plain.precomposedStringWithCanonicalMapping.UTF8String);
		}
		return NULL;
	}
}
*/
import "C"

import "unsafe"

func previewsSupported() bool { return C.steadPreviewsSupported() != 0 }

func markdownPlain(raw string) (string, bool) {
	cRaw := C.CString(raw)
	defer C.free(unsafe.Pointer(cRaw))
	plain := C.steadMarkdownPlain(cRaw)
	if plain == nil {
		return "", false
	}
	defer C.free(unsafe.Pointer(plain))
	return C.GoString(plain), true
}
