package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>

// 0 follows the system, 1 is light, 2 is dark. The interface follows it, as
// does what macOS draws: window buttons, menus and dialogs.
static void setTheme(int theme) {
	void (^set)(void) = ^{
		NSAppearanceName name = theme == 1 ? NSAppearanceNameAqua : NSAppearanceNameDarkAqua;
		NSApp.appearance = theme == 0 ? nil : [NSAppearance appearanceNamed:name]; // without NSApp, as in server mode, a no-op
	};
	if ([NSThread isMainThread]) set();
	else dispatch_async(dispatch_get_main_queue(), set);
}
*/
import "C"

func applyTheme(theme string) {
	C.setTheme(map[string]C.int{"light": 1, "dark": 2}[theme])
}
