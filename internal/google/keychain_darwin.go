//go:build darwin && cgo

package google

// The login keychain, through the Security framework rather than
// /usr/bin/security: an item is readable without a prompt only by the program
// that created it, recognised by its signature. One made by `security` is
// readable by anything that can run `security`.

/*
#cgo CFLAGS: -Wno-deprecated-declarations
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>

static CFMutableDictionaryRef kc_query(const char *svc, const char *acct) {
	CFMutableDictionaryRef q = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFStringRef s = CFStringCreateWithCString(NULL, svc, kCFStringEncodingUTF8);
	CFStringRef a = CFStringCreateWithCString(NULL, acct, kCFStringEncodingUTF8);
	CFDictionarySetValue(q, kSecClass, kSecClassGenericPassword);
	CFDictionarySetValue(q, kSecAttrService, s);
	CFDictionarySetValue(q, kSecAttrAccount, a);
	CFRelease(s);
	CFRelease(a);
	return q;
}

// A prompt on an unattended Mac would block for ever: fail instead.
static void kc_no_prompts(void) { SecKeychainSetUserInteractionAllowed(false); }

static OSStatus kc_set(const char *svc, const char *acct, const void *data, long len) {
	CFMutableDictionaryRef q = kc_query(svc, acct);
	CFDataRef d = CFDataCreate(NULL, data, len);
	CFMutableDictionaryRef change = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(change, kSecValueData, d);
	OSStatus st = SecItemUpdate(q, change);
	if (st == errSecItemNotFound) {
		CFDictionarySetValue(q, kSecValueData, d);
		st = SecItemAdd(q, NULL);
	}
	CFRelease(change);
	CFRelease(d);
	CFRelease(q);
	return st;
}

static OSStatus kc_get(const char *svc, const char *acct, void **out, long *len) {
	CFMutableDictionaryRef q = kc_query(svc, acct);
	CFDictionarySetValue(q, kSecReturnData, kCFBooleanTrue);
	CFDictionarySetValue(q, kSecMatchLimit, kSecMatchLimitOne);
	CFTypeRef r = NULL;
	OSStatus st = SecItemCopyMatching(q, &r);
	CFRelease(q);
	if (st != errSecSuccess) return st;
	*len = CFDataGetLength((CFDataRef)r);
	*out = malloc(*len + 1);
	memcpy(*out, CFDataGetBytePtr((CFDataRef)r), *len);
	CFRelease(r);
	return st;
}

static OSStatus kc_delete(const char *svc, const char *acct) {
	CFMutableDictionaryRef q = kc_query(svc, acct);
	OSStatus st = SecItemDelete(q);
	CFRelease(q);
	return st;
}
*/
import "C"

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unsafe"
)

type keychain struct{}

func newStore() store { C.kc_no_prompts(); return keychain{} }

func kcErr(st C.OSStatus) error {
	switch st {
	case C.errSecSuccess:
		return nil
	case C.errSecItemNotFound:
		return errNoItem
	case C.errSecAuthFailed, C.errSecInteractionNotAllowed:
		return fmt.Errorf("the keychain would not open (%d): it is closed to SSH sessions and cron, and to an mm without the Meta-Me signature", int(st))
	}
	return fmt.Errorf("keychain error %d", int(st))
}

func (keychain) set(account string, data []byte) error {
	svc, acct := C.CString(service), C.CString(account)
	defer C.free(unsafe.Pointer(svc))
	defer C.free(unsafe.Pointer(acct))
	p := C.CBytes(data)
	defer C.free(p)
	return kcErr(C.kc_set(svc, acct, p, C.long(len(data))))
}

func (keychain) get(account string) ([]byte, error) {
	svc, acct := C.CString(service), C.CString(account)
	defer C.free(unsafe.Pointer(svc))
	defer C.free(unsafe.Pointer(acct))
	var p unsafe.Pointer
	var n C.long
	if err := kcErr(C.kc_get(svc, acct, &p, &n)); err != nil {
		return nil, err
	}
	defer C.free(p)
	return C.GoBytes(p, C.int(n)), nil
}

func (keychain) delete(account string) error {
	svc, acct := C.CString(service), C.CString(account)
	defer C.free(unsafe.Pointer(svc))
	defer C.free(unsafe.Pointer(acct))
	return kcErr(C.kc_delete(svc, acct))
}

// checkSigned refuses to create an item from an unsigned build: the keychain
// would tie it to that exact binary, and the next build could not read it.
func checkSigned() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	out, _ := exec.Command("/usr/bin/codesign", "-dv", self).CombinedOutput()
	s := string(out)
	if strings.Contains(s, "Identifier=uk.metame.mm\n") && strings.Contains(s, "TeamIdentifier=") && !strings.Contains(s, "TeamIdentifier=not set") {
		return nil
	}
	return fmt.Errorf("this mm is not signed with Developer ID, so its next build could not read what it saves. From source: scripts/install-local.sh")
}
