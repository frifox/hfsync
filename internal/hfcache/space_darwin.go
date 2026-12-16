package hfcache

/*
#cgo LDFLAGS: -framework CoreFoundation
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>

// The space macOS can make available on path's volume, counting what it clears
// by itself when needed (Time Machine snapshots, caches), or -1.
static long long available(const char *path, long n) {
	long long out = -1;
	CFURLRef url = CFURLCreateFromFileSystemRepresentation(NULL, (const UInt8 *)path, n, true);
	if (!url) return out;
	CFNumberRef v = NULL;
	if (CFURLCopyResourcePropertyForKey(url, kCFURLVolumeAvailableCapacityForImportantUsageKey, &v, NULL) && v) {
		if (!CFNumberGetValue(v, kCFNumberLongLongType, &out)) out = -1;
		CFRelease(v);
	}
	CFRelease(url);
	return out;
}
*/
import "C"

import "unsafe"

func systemAvailable(path string) int64 {
	p := C.CString(path)
	defer C.free(unsafe.Pointer(p))
	return int64(C.available(p, C.long(len(path))))
}
