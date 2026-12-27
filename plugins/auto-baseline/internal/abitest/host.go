// Package abitest calls the resident plugin through a minimal ABI v1 host
// table. It is linked only by the native entrypoint tests.
package abitest

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct { void *ptr; size_t len; } buffer;
typedef struct {
	uint32_t abi_version;
	int (*call)(char*, uint8_t*, size_t, buffer*);
	void (*free_buffer)(void*, size_t);
	void (*shutdown)(void);
} plugin_api;

extern int cliproxy_plugin_init(void*, plugin_api*);

static int invoke(plugin_api *api, char *method, size_t size, buffer *response) {
	return api->call(method, NULL, size, response);
}
static void release(plugin_api *api, buffer response) {
	api->free_buffer(response.ptr, response.len);
}
static void shutdown_plugin(plugin_api *api) { api->shutdown(); }
*/
import "C"

import "unsafe"

type API struct{ table C.plugin_api }

func (a *API) Init() int { return int(C.cliproxy_plugin_init(nil, &a.table)) }

func (a *API) Valid() bool {
	return a.table.abi_version == 1 && a.table.call != nil && a.table.free_buffer != nil && a.table.shutdown != nil
}

// Call passes a nil request and a caller-provided initial response. An empty
// method exercises the null-pointer path. The caller owns the returned buffer.
func (a *API) Call(method string, size uintptr, initial unsafe.Pointer) (int, unsafe.Pointer, uintptr) {
	var name *C.char
	if method != "" {
		name = C.CString(method)
		defer C.free(unsafe.Pointer(name))
	}
	response := C.buffer{ptr: initial, len: 1}
	code := C.invoke(&a.table, name, C.size_t(size), &response)
	return int(code), response.ptr, uintptr(response.len)
}

func (a *API) Free(ptr unsafe.Pointer, size uintptr) {
	C.release(&a.table, C.buffer{ptr: ptr, len: C.size_t(size)})
}

func (a *API) Shutdown() { C.shutdown_plugin(&a.table) }
