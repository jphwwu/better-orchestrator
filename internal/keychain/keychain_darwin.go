//go:build darwin

package keychain

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#include <stdlib.h>
#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

// boQuery is the query of one generic password by service and account.
static CFMutableDictionaryRef boQuery(const char *service, const char *account) {
	CFMutableDictionaryRef query = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFStringRef serviceName = CFStringCreateWithCString(NULL, service, kCFStringEncodingUTF8);
	CFStringRef accountName = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);
	CFDictionarySetValue(query, kSecClass, kSecClassGenericPassword);
	CFDictionarySetValue(query, kSecAttrService, serviceName);
	CFDictionarySetValue(query, kSecAttrAccount, accountName);
	CFRelease(serviceName);
	CFRelease(accountName);
	return query;
}

// boFind copies the password data into a buffer the caller clears and frees.
static OSStatus boFind(const char *service, const char *account, void **data, size_t *length) {
	CFMutableDictionaryRef query = boQuery(service, account);
	CFDictionarySetValue(query, kSecReturnData, kCFBooleanTrue);
	CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitOne);
	CFTypeRef result = NULL;
	OSStatus status = SecItemCopyMatching(query, &result);
	CFRelease(query);
	if (status != errSecSuccess) {
		return status;
	}
	if (result == NULL || CFGetTypeID(result) != CFDataGetTypeID()) {
		if (result != NULL) {
			CFRelease(result);
		}
		return errSecItemNotFound;
	}
	CFIndex size = CFDataGetLength((CFDataRef)result);
	void *buffer = malloc(size > 0 ? (size_t)size : 1);
	if (buffer == NULL) {
		CFRelease(result);
		return errSecAllocate;
	}
	memcpy(buffer, CFDataGetBytePtr((CFDataRef)result), (size_t)size);
	CFRelease(result);
	*data = buffer;
	*length = (size_t)size;
	return errSecSuccess;
}

// boAdd adds the item. Without an explicit access object the Keychain gives
// the calling application, this binary, access and no other.
static OSStatus boAdd(const char *service, const char *account, const void *secret, size_t length) {
	CFMutableDictionaryRef query = boQuery(service, account);
	CFDataRef value = CFDataCreate(NULL, secret, (CFIndex)length);
	CFStringRef label = CFStringCreateWithCString(NULL, service, kCFStringEncodingUTF8);
	CFDictionarySetValue(query, kSecValueData, value);
	CFDictionarySetValue(query, kSecAttrLabel, label);
	OSStatus status = SecItemAdd(query, NULL);
	CFRelease(value);
	CFRelease(label);
	CFRelease(query);
	return status;
}

static OSStatus boDelete(const char *service, const char *account) {
	CFMutableDictionaryRef query = boQuery(service, account);
	OSStatus status = SecItemDelete(query);
	CFRelease(query);
	return status;
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

// securityBackend is the login Keychain through the Security framework.
type securityBackend struct{}

// NewBackend returns the Keychain of this Mac.
func NewBackend() Backend { return securityBackend{} }

func cStrings(service, account string) (*C.char, *C.char, func()) {
	cService, cAccount := C.CString(service), C.CString(account)
	return cService, cAccount, func() {
		C.free(unsafe.Pointer(cService))
		C.free(unsafe.Pointer(cAccount))
	}
}

func (securityBackend) Find(service, account string) ([]byte, error) {
	cService, cAccount, free := cStrings(service, account)
	defer free()

	var data unsafe.Pointer
	var length C.size_t
	if status := C.boFind(cService, cAccount, &data, &length); status != C.errSecSuccess {
		return nil, Status(status)
	}
	secret := C.GoBytes(data, C.int(length))
	C.memset(data, 0, length)
	C.free(data)
	return secret, nil
}

// Store adds the item. An item that exists already is removed first and
// added again, rather than updated in place: SecItemUpdate keeps the old
// item's access list, which may name another program (for example
// /usr/bin/security when the item was added by hand), and only a new item
// names this binary alone.
func (b securityBackend) Store(service, account string, secret []byte) error {
	cService, cAccount, free := cStrings(service, account)
	defer free()

	var pointer unsafe.Pointer
	if len(secret) > 0 {
		pointer = unsafe.Pointer(&secret[0])
	}
	status := C.boAdd(cService, cAccount, pointer, C.size_t(len(secret)))
	if Status(status) == statusDuplicate {
		if err := b.Delete(service, account); err != nil && !errors.Is(err, statusItemNotFound) {
			return err
		}
		status = C.boAdd(cService, cAccount, pointer, C.size_t(len(secret)))
	}
	if status != C.errSecSuccess {
		return Status(status)
	}
	return nil
}

func (securityBackend) Delete(service, account string) error {
	cService, cAccount, free := cStrings(service, account)
	defer free()

	if status := C.boDelete(cService, cAccount); status != C.errSecSuccess {
		return Status(status)
	}
	return nil
}
