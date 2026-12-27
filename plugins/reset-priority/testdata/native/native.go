// Package native is a test host for the plugin's exported ABI v1 table.
// Go test files cannot import C directly.
package native

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct { void *ptr; size_t len; } buffer;
typedef struct {
	uint32_t version;
	int (*call)(char *, uint8_t *, size_t, buffer *);
	void (*free_buffer)(void *, size_t);
	void (*shutdown)(void);
} api;

extern int cliproxy_plugin_init(void *, api *);

static int call(api *a, char *method, uint8_t *request, size_t length, buffer *reply) {
	if (reply) {
		static char dirty;
		reply->ptr = &dirty;
		reply->len = 1;
	}
	return a->call(method, request, length, reply);
}
static void release(api *a, buffer b) { a->free_buffer(b.ptr, b.len); }
static void shutdown_plugin(api *a) { a->shutdown(); }
*/
import "C"

import "unsafe"

type API struct{ table C.api }

func (a *API) Init() int { return int(C.cliproxy_plugin_init(nil, &a.table)) }

func (a *API) Valid() bool {
	v := &a.table
	return v.version == 1 && v.call != nil && v.free_buffer != nil && v.shutdown != nil
}

func (a *API) Shutdown() { C.shutdown_plugin(&a.table) }

type Buffer struct{ value C.buffer }

func (b Buffer) Bytes() []byte           { return C.GoBytes(b.value.ptr, C.int(b.value.len)) }
func (b Buffer) Empty() bool             { return b.value.ptr == nil && b.value.len == 0 }
func (b Buffer) Pointer() unsafe.Pointer { return b.value.ptr }

func (a *API) Free(b Buffer) { C.release(&a.table, b.value) }

// Call accepts an independent length to exercise the ABI's input checks.
func (a *API) Call(method string, raw []byte, length int, out *Buffer) int {
	var name *C.char
	if method != "" {
		name = C.CString(method)
		defer C.free(unsafe.Pointer(name))
	}
	var reply *C.buffer
	if out != nil {
		reply = &out.value
	}
	return int(C.call(&a.table, name, (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(raw))), C.size_t(length), reply))
}
