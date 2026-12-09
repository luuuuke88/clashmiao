#ifndef CLASHMIAO_DART_BRIDGE_H
#define CLASHMIAO_DART_BRIDGE_H

#include <stdbool.h>
#include <stdint.h>

// 初始化 Dart Native API 动态链接入口（传入 NativeApi.initializeApiDLData）。
// 幂等，返回 0 表示成功，-1 表示版本不兼容或参数无效。
intptr_t cm_dart_init_api_dl(void* data);

// 通过已初始化的 Dart_PostCObject_DL 向目标 SendPort 投递 UTF-8 字符串副本。
// Dart VM 在函数返回前已完成拷贝，调用方可在返回后立刻释放 str。
bool cm_dart_post_string(int64_t port, const char* str);

#endif
