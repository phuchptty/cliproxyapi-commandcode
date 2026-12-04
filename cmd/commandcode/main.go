package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);

static int invoke_host(const cliproxy_host_api* host, const char* method, const uint8_t* request, size_t len, cliproxy_buffer* response) {
	return host->call(host->host_ctx, method, request, len, response);
}

static void free_host_response(const cliproxy_host_api* host, void* ptr, size_t len) {
	host->free_buffer(ptr, len);
}
*/
import "C"

import (
	"encoding/json"
	"errors"
	"unsafe"

	"cpa-cmdc/internal/plugin"
)

const abiVersion uint32 = 1

var buildVersion = "0.1.0"
var commandCode *plugin.Plugin

type envelope struct {
	OK     bool                   `json:"ok"`
	Result json.RawMessage        `json:"result,omitempty"`
	Error  *plugin.ExecutionError `json:"error,omitempty"`
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if host == nil || host.abi_version != C.uint32_t(abiVersion) || plugin == nil {
		return 1
	}

	commandCode = newPlugin(host)
	plugin.abi_version = C.uint32_t(abiVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

func newPlugin(host *C.cliproxy_host_api) *plugin.Plugin {
	return plugin.New(buildVersion, func(method string, request, result any) error {
		if host.call == nil || host.free_buffer == nil {
			return errors.New("CPA host callbacks are unavailable")
		}
		payload, err := json.Marshal(request)
		if err != nil {
			return err
		}
		methodName := C.CString(method)
		defer C.free(unsafe.Pointer(methodName))
		var response C.cliproxy_buffer
		status := C.invoke_host(host, methodName, (*C.uint8_t)(unsafe.Pointer(&payload[0])), C.size_t(len(payload)), &response)
		if response.ptr != nil {
			defer C.free_host_response(host, response.ptr, response.len)
		}
		if status != 0 || response.ptr == nil || response.len > 8<<20 {
			return errors.New("CPA host callback failed")
		}
		var reply envelope
		if err := json.Unmarshal(C.GoBytes(response.ptr, C.int(response.len)), &reply); err != nil || !reply.OK {
			return errors.New("CPA host callback failed")
		}
		return json.Unmarshal(reply.Result, result)
	})
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required"))
		return 1
	}
	result, errHandle := commandCode.Call(C.GoString(method), C.GoBytes(unsafe.Pointer(request), C.int(requestLen)))
	if errHandle != nil {
		var executionError *plugin.ExecutionError
		if errors.As(errHandle, &executionError) {
			raw, _ := json.Marshal(envelope{Error: executionError})
			writeResponse(response, raw)
			return 1
		}
		writeResponse(response, errorEnvelope("plugin_error", errHandle.Error()))
		return 1
	}
	raw, err := json.Marshal(map[string]any{"ok": true, "result": result})
	if err != nil {
		writeResponse(response, errorEnvelope("plugin_error", "invalid response"))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, len C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
	_ = len
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() { commandCode.Close() }

func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(envelope{Error: &plugin.ExecutionError{Code: code, Message: message}})
	return raw
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}
