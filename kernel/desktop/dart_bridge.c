#include "dart_bridge.h"

#include <stddef.h>
#include <string.h>

#define CM_DART_API_DL_MAJOR_VERSION 2

typedef int64_t cm_dart_port_t;

typedef struct {
  const char* name;
  void (*function)(void);
} cm_dart_api_entry_t;

typedef struct {
  const int major;
  const int minor;
  const cm_dart_api_entry_t* const functions;
} cm_dart_api_t;

typedef enum {
  cm_dart_cobject_kNull = 0,
  cm_dart_cobject_kBool,
  cm_dart_cobject_kInt32,
  cm_dart_cobject_kInt64,
  cm_dart_cobject_kDouble,
  cm_dart_cobject_kString,
  cm_dart_cobject_kArray,
  cm_dart_cobject_kTypedData,
  cm_dart_cobject_kExternalTypedData,
  cm_dart_cobject_kSendPort,
  cm_dart_cobject_kCapability,
  cm_dart_cobject_kNativePointer,
  cm_dart_cobject_kUnsupported,
  cm_dart_cobject_kUnmodifiableExternalTypedData,
  cm_dart_cobject_kNumberOfTypes
} cm_dart_cobject_type_t;

// 严格对齐 Dart SDK dart_native_api.h 中 Dart_CObject 的 C ABI 布局。
typedef struct _cm_dart_cobject {
  cm_dart_cobject_type_t type;
  union {
    bool as_bool;
    int32_t as_int32;
    int64_t as_int64;
    double as_double;
    const char* as_string;
    struct {
      cm_dart_port_t id;
      cm_dart_port_t origin_id;
    } as_send_port;
    struct {
      int64_t id;
    } as_capability;
    struct {
      intptr_t length;
      struct _cm_dart_cobject** values;
    } as_array;
    struct {
      int type;
      intptr_t length;
      const uint8_t* values;
    } as_typed_data;
    struct {
      int type;
      intptr_t length;
      uint8_t* data;
      void* peer;
      void (*callback)(void*, void*);
    } as_external_typed_data;
    struct {
      intptr_t ptr;
      intptr_t size;
      void (*callback)(void*, void*);
    } as_native_pointer;
  } value;
} cm_dart_cobject_t;

typedef bool (*cm_dart_post_cobject_fn)(cm_dart_port_t port_id, cm_dart_cobject_t* message);

static cm_dart_post_cobject_fn g_post_cobject = NULL;

intptr_t cm_dart_init_api_dl(void* data) {
  if (data == NULL) {
    return -1;
  }
  const cm_dart_api_t* api = (const cm_dart_api_t*)data;
  if (api->major != CM_DART_API_DL_MAJOR_VERSION || api->functions == NULL) {
    return -1;
  }
  const cm_dart_api_entry_t* entry = api->functions;
  while (entry->name != NULL) {
    if (strcmp(entry->name, "Dart_PostCObject") == 0) {
      cm_dart_post_cobject_fn fn = (cm_dart_post_cobject_fn)entry->function;
      __atomic_store_n(&g_post_cobject, fn, __ATOMIC_RELEASE);
      return fn != NULL ? 0 : -1;
    }
    entry++;
  }
  return -1;
}

bool cm_dart_post_string(int64_t port, const char* str) {
  if (port <= 0 || str == NULL) {
    return false;
  }
  cm_dart_post_cobject_fn fn = __atomic_load_n(&g_post_cobject, __ATOMIC_ACQUIRE);
  if (fn == NULL) {
    return false;
  }
  cm_dart_cobject_t obj;
  memset(&obj, 0, sizeof(obj));
  obj.type = cm_dart_cobject_kString;
  obj.value.as_string = str;
  return fn(port, &obj);
}
