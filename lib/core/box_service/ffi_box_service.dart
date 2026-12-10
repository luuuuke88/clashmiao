import 'dart:async';
import 'dart:convert';
import 'dart:ffi';
import 'dart:io';
import 'dart:isolate';

import 'package:flutter/foundation.dart';

import 'package:clashmiao/core/box_service/box_service.dart';
import 'package:clashmiao/core/box_service/model/box_alert.dart';
import 'package:clashmiao/core/box_service/model/box_service_exception.dart';
import 'package:clashmiao/core/box_service/model/box_stats.dart';
import 'package:clashmiao/core/box_service/model/box_status.dart';
import 'package:clashmiao/core/box_service/model/directories.dart';
import 'package:clashmiao/core/box_service/model/outbound.dart';
import 'package:ffi/ffi.dart';
import 'package:path/path.dart' as p;
import 'package:rxdart/rxdart.dart';

typedef GoUint8 = UnsignedChar;

/// 内核报告「上一个实例还没停」时的错误文本片段。
const kInstanceNotStopped = 'instance not stopped';

/// 启动一次；若内核返回 [kInstanceNotStopped]，先 stop 再启动一次。
///
/// 这个重试以前在连接控制器里靠 `e.toString().contains(...)` 做字符串匹配；
/// 现在属于 FFI 层自己的事（只有它知道这条错误文本从哪来），控制器与端口只
/// 看到最终结果。返回空字符串表示成功，否则是最后一次的错误文本。
@visibleForTesting
Future<String> startWithStopRetry({
  required FutureOr<String> Function() start,
  required FutureOr<String> Function() stop,
  Future<void> Function(Duration) delay = Future<void>.delayed,
  Duration settle = const Duration(milliseconds: 500),
}) async {
  final first = await start();
  if (!first.contains(kInstanceNotStopped)) return first;
  final stopDetail = await stop();
  if (stopDetail.isNotEmpty) {
    // 停不掉或清理/恢复代理失败：必须透传 restore sysproxy 与清理错误，防止上层误判安全跳过还原。
    debugPrint('start 重试前 stop 失败: $stopDetail');
    return '$first; restore sysproxy: $stopDetail';
  }
  await delay(settle);
  return await start();
}

/// FFI 函数签名定义
typedef SetupNative = Pointer<Char> Function(
  Pointer<Char>,
  Pointer<Char>,
  Pointer<Char>,
  Int64,
  GoUint8,
);
typedef SetupDart = Pointer<Char> Function(
  Pointer<Char>,
  Pointer<Char>,
  Pointer<Char>,
  int,
  int,
);

typedef StartNative = Pointer<Char> Function(Pointer<Char>, GoUint8);
typedef StartDart = Pointer<Char> Function(Pointer<Char>, int);

typedef StopNative = Pointer<Char> Function();
typedef StopDart = Pointer<Char> Function();

typedef RestartNative = Pointer<Char> Function(Pointer<Char>, GoUint8);
typedef RestartDart = Pointer<Char> Function(Pointer<Char>, int);

typedef ParseNative = Pointer<Char> Function(
  Pointer<Char>,
  Pointer<Char>,
  GoUint8,
);
typedef ParseDart = Pointer<Char> Function(Pointer<Char>, Pointer<Char>, int);

typedef ChangeConfigOptionsNative = Pointer<Char> Function(Pointer<Char>);
typedef ChangeConfigOptionsDart = Pointer<Char> Function(Pointer<Char>);

typedef GenerateConfigNative = Pointer<Char> Function(Pointer<Char>);
typedef GenerateConfigDart = Pointer<Char> Function(Pointer<Char>);

typedef GenerateWarpConfigNative = Pointer<Char> Function(
  Pointer<Char>,
  Pointer<Char>,
  Pointer<Char>,
);
typedef GenerateWarpConfigDart = Pointer<Char> Function(
  Pointer<Char>,
  Pointer<Char>,
  Pointer<Char>,
);

typedef SelectOutboundNative = Pointer<Char> Function(
  Pointer<Char>,
  Pointer<Char>,
);
typedef SelectOutboundDart = Pointer<Char> Function(
  Pointer<Char>,
  Pointer<Char>,
);

typedef UrlTestNative = Pointer<Char> Function(Pointer<Char>);
typedef UrlTestDart = Pointer<Char> Function(Pointer<Char>);

typedef SetupOnceNative = Void Function(Pointer<Void>);
typedef SetupOnceDart = void Function(Pointer<Void>);

typedef StartCommandClientNative = Pointer<Char> Function(Int32, Int64);
typedef StartCommandClientDart = Pointer<Char> Function(int, int);

typedef StopCommandClientNative = Pointer<Char> Function(Int32);
typedef StopCommandClientDart = Pointer<Char> Function(int);

typedef FreeStringNative = Void Function(Pointer<Char>);
typedef FreeStringDart = void Function(Pointer<Char>);

String _resolveLibraryPath() {
  if (Platform.isWindows) return p.join('', 'libcore.dll');
  if (Platform.isMacOS) return p.join('', 'libcore.dylib');
  return p.join('', 'libcore.so');
}

T _withCString<T>(String value, T Function(Pointer<Char> ptr) fn) {
  final ptr = value.toNativeUtf8();
  try {
    return fn(ptr.cast());
  } finally {
    malloc.free(ptr);
  }
}

String _takeAndFree(FreeStringDart freeStr, Pointer<Char> Function() call) {
  final ptr = call();
  if (ptr == nullptr) return '';
  try {
    return ptr.cast<Utf8>().toDartString();
  } finally {
    freeStr(ptr);
  }
}

T _withNativeLib<T>(
  String libPath,
  T Function(DynamicLibrary lib, FreeStringDart freeStr) fn,
) {
  final lib = DynamicLibrary.open(libPath);
  final freeStr = lib.lookupFunction<FreeStringNative, FreeStringDart>(
    'freeString',
  );
  return fn(lib, freeStr);
}

/// 桌面端 FFI 实现
///
/// macOS/Windows/Linux 通过 dart:ffi 直接加载 sing-box 动态库
class FFIBoxService implements BoxService, DisposableBoxService {
  late final DynamicLibrary _lib;
  late final String _libPath;

  late final SetupDart _setup;
  late final SelectOutboundDart _selectOutbound;
  late final UrlTestDart _urlTest;
  late final SetupOnceDart _setupOnce;
  late final StartCommandClientDart _startCommandClient;
  late final StopCommandClientDart _stopCommandClient;
  late final ChangeConfigOptionsDart _changeConfigOptions;
  late final FreeStringDart _freeString;

  late final ValueStream<BoxStatus> _status;
  late final ReceivePort _statusReceiver;
  Stream<BoxStats>? _statsStream;
  Stream<List<OutboundGroup>>? _groupsStream;

  /// 由 [dispose] 关闭（见 [DisposableBoxService]）。
  final _networkChangedController = StreamController<void>.broadcast();

  /// `init()` 是否已经跑过。`_statusReceiver` 是 `late final`，没 init 就读会抛
  /// LateInitializationError——[dispose] 必须能在"创建了但从没 init"的实例上
  /// 安全调用（工厂里 `FFIBoxService()` 构造成功但 init 失败就是这种情形）。
  bool _initialized = false;

  /// 加载动态库
  void _loadLibrary() {
    _libPath = _resolveLibraryPath();
    _lib = DynamicLibrary.open(_libPath);

    _setupOnce = _lib.lookupFunction<SetupOnceNative, SetupOnceDart>(
      'setupOnce',
    );
    _setup = _lib.lookupFunction<SetupNative, SetupDart>('setup');
    _selectOutbound = _lib
        .lookupFunction<SelectOutboundNative, SelectOutboundDart>(
          'selectOutbound',
        );
    _urlTest = _lib.lookupFunction<UrlTestNative, UrlTestDart>('urlTest');
    _startCommandClient = _lib
        .lookupFunction<StartCommandClientNative, StartCommandClientDart>(
          'startCommandClient',
        );
    _stopCommandClient = _lib
        .lookupFunction<StopCommandClientNative, StopCommandClientDart>(
          'stopCommandClient',
        );
    _changeConfigOptions = _lib
        .lookupFunction<ChangeConfigOptionsNative, ChangeConfigOptionsDart>(
          'changeConfigOptions',
        );
    _freeString = _lib.lookupFunction<FreeStringNative, FreeStringDart>(
      'freeString',
    );
  }

  @override
  Future<void> init() async {
    _loadLibrary();

    _statusReceiver = ReceivePort('service status');
    _initialized = true;
    final source = _statusReceiver
        .asBroadcastStream()
        .map((event) => jsonDecode(event as String))
        .map(_parseStatus);
    _status = ValueConnectableStream.seeded(
      source,
      const BoxStopped(),
    ).autoConnect();
  }

  @override
  Future<void> changeConfigOptions(String jsonOptions) async {
    final err = _withCString(
      jsonOptions,
      (optPtr) => _takeAndFree(_freeString, () => _changeConfigOptions(optPtr)),
    );
    if (err.isNotEmpty) throw Exception('changeConfigOptions failed: $err');
  }

  @override
  Future<void> setup(AppDirectories directories, {bool debug = false}) async {
    _setupOnce(NativeApi.initializeApiDLData);
    final err = _withCString(
      directories.baseDir.path,
      (basePtr) => _withCString(
        directories.workingDir.path,
        (workPtr) => _withCString(
          directories.tempDir.path,
          (tempPtr) => _takeAndFree(
            _freeString,
            () => _setup(
              basePtr,
              workPtr,
              tempPtr,
              _statusReceiver.sendPort.nativePort,
              debug ? 1 : 0,
            ),
          ),
        ),
      ),
    );

    if (err.isNotEmpty) {
      throw Exception('setup failed: $err');
    }
  }

  /// 见 [DisposableBoxService]。由 `boxServiceProvider` 的 `ref.onDispose`
  /// 调用；生产环境里 provider 与进程同生命周期，所以正常运行时不会走到这里，
  /// 它保证的是"万一 service 被重建"时旧实例的资源能被真正放掉。
  ///
  /// 幂等：`_networkChangedController.close()` 重复调用是安全的（Dart 的
  /// StreamController 允许），ReceivePort 用 `_initialized` 守卫——它是
  /// `late final`，没跑过 init 就读会抛 LateInitializationError，而
  /// "构造成功但 init 失败"是真实存在的路径（见 `BoxService()` 工厂的 catch）。
  @override
  Future<void> dispose() async {
    await _networkChangedController.close();
    if (_initialized) {
      // ReceivePort 不关的话，对应的 isolate 端口会一直存活。
      _statusReceiver.close();
    }
  }

  @override
  Future<String?> validateConfig(
    String path,
    String tempPath, {
    bool debug = false,
  }) async {
    final libPath = _libPath;
    final err = await Isolate.run(
      () => _withNativeLib(libPath, (lib, freeStr) {
        final parseFn = lib.lookupFunction<ParseNative, ParseDart>('parse');
        return _withCString(
          path,
          (outPtr) => _withCString(
            tempPath,
            (inPtr) => _takeAndFree(
              freeStr,
              () => parseFn(outPtr, inPtr, debug ? 1 : 0),
            ),
          ),
        );
      }),
    );

    if (err.isNotEmpty) return err;
    return null;
  }

  @override
  Future<void> start(String configPath, {String name = ''}) async {
    final libPath = _libPath;
    Future<String> startOnce() => Isolate.run(
      () => _withNativeLib(libPath, (lib, freeStr) {
        final startFn = lib.lookupFunction<StartNative, StartDart>('start');
        return _withCString(
          configPath,
          (cfgPtr) => _takeAndFree(freeStr, () => startFn(cfgPtr, 0)),
        );
      }),
    );

    Future<String> stopOnce() => Isolate.run(
      () => _withNativeLib(libPath, (lib, freeStr) {
        final stopFn = lib.lookupFunction<StopNative, StopDart>('stop');
        return _takeAndFree(freeStr, () => stopFn());
      }),
    );

    final err = await startWithStopRetry(start: startOnce, stop: stopOnce);
    if (err.isNotEmpty) throw BoxServiceException('start', err);
  }

  @override
  Future<void> stop() async {
    final libPath = _libPath;
    final err = await Isolate.run(
      () => _withNativeLib(libPath, (lib, freeStr) {
        final stopFn = lib.lookupFunction<StopNative, StopDart>('stop');
        return _takeAndFree(freeStr, () => stopFn());
      }),
    );
    if (err.isNotEmpty) throw BoxServiceException('stop', err);
  }

  @override
  Future<void> restart(String configPath, {String name = ''}) async {
    final libPath = _libPath;
    final err = await Isolate.run(
      () => _withNativeLib(libPath, (lib, freeStr) {
        final restartFn = lib.lookupFunction<RestartNative, RestartDart>(
          'restart',
        );
        return _withCString(
          configPath,
          (cfgPtr) => _takeAndFree(freeStr, () => restartFn(cfgPtr, 0)),
        );
      }),
    );

    if (err.isNotEmpty) throw BoxServiceException('restart', err);
  }

  @override
  Future<void> selectOutbound(String groupTag, String outboundTag) async {
    final err = _withCString(
      groupTag,
      (gPtr) => _withCString(
        outboundTag,
        (oPtr) => _takeAndFree(_freeString, () => _selectOutbound(gPtr, oPtr)),
      ),
    );

    if (err.isNotEmpty) throw BoxServiceException('selectOutbound', err);
  }

  @override
  Future<void> urlTest(String groupTag) async {
    final err = _withCString(
      groupTag,
      (gPtr) => _takeAndFree(_freeString, () => _urlTest(gPtr)),
    );
    if (err.isNotEmpty) throw BoxServiceException('urlTest', err);
  }

  @override
  Stream<BoxStatus> watchStatus() => _status;

  @override
  Stream<BoxAlert> watchAlerts() => const Stream.empty();

  @override
  Stream<BoxStats> watchStats() {
    if (_statsStream != null) return _statsStream!;

    final receiver = ReceivePort('stats');
    final stream = receiver
        .asBroadcastStream(
          onCancel: (_) {
            _takeAndFree(_freeString, () => _stopCommandClient(1));
            receiver.close();
            _statsStream = null;
          },
        )
        .map((event) {
          if (event is String) {
            return BoxStats.fromJson(jsonDecode(event) as Map<String, dynamic>);
          }
          return BoxStats.empty;
        });

    try {
      final err = _takeAndFree(
        _freeString,
        () => _startCommandClient(1, receiver.sendPort.nativePort),
      );
      if (err.isNotEmpty) throw Exception('watchStats failed: $err');
    } catch (e) {
      receiver.close();
      rethrow;
    }

    return _statsStream = stream;
  }

  @override
  Stream<List<OutboundGroup>> watchGroups() {
    if (_groupsStream != null) return _groupsStream!;

    final receiver = ReceivePort('groups');
    final stream = receiver
        .asBroadcastStream(
          onCancel: (_) {
            _takeAndFree(_freeString, () => _stopCommandClient(5));
            receiver.close();
            _groupsStream = null;
          },
        )
        .map((event) {
          if (event is String) {
            final list = jsonDecode(event) as List;
            return list
                .map((e) => OutboundGroup.fromJson(e as Map<String, dynamic>))
                .toList();
          }
          return <OutboundGroup>[];
        });

    try {
      final err = _takeAndFree(
        _freeString,
        () => _startCommandClient(5, receiver.sendPort.nativePort),
      );
      if (err.isNotEmpty) throw Exception('watchGroups failed: $err');
    } catch (e) {
      receiver.close();
      rethrow;
    }

    return _groupsStream = stream;
  }

  @override
  Future<String?> generateFullConfig(String path) async {
    final libPath = _libPath;
    final response = await Isolate.run(
      () => _withNativeLib(libPath, (lib, freeStr) {
        final genFn = lib
            .lookupFunction<GenerateConfigNative, GenerateConfigDart>(
              'generateConfig',
            );
        return _withCString(
          path,
          (pathPtr) => _takeAndFree(freeStr, () => genFn(pathPtr)),
        );
      }),
    );
    if (response.startsWith('error')) {
      return null;
    }
    return response;
  }

  @override
  Future<String?> generateWarpConfig({
    required String licenseKey,
    String? previousAccountId,
    String? previousAccessToken,
  }) async {
    final libPath = _libPath;
    final prevId = previousAccountId ?? '';
    final prevToken = previousAccessToken ?? '';
    final response = await Isolate.run(
      () => _withNativeLib(libPath, (lib, freeStr) {
        final warpFn = lib
            .lookupFunction<GenerateWarpConfigNative, GenerateWarpConfigDart>(
              'generateWarpConfig',
            );
        return _withCString(
          licenseKey,
          (kPtr) => _withCString(
            prevId,
            (idPtr) => _withCString(
              prevToken,
              (tokPtr) =>
                  _takeAndFree(freeStr, () => warpFn(kPtr, idPtr, tokPtr)),
            ),
          ),
        );
      }),
    );
    if (response.startsWith('error')) {
      return null;
    }
    return response;
  }

  @override
  Future<void> clearLogs() async {
    // 桌面端日志由文件管理，直接清空内存缓存即可
  }

  @override
  Stream<List<String>> watchLogs(String path) async* {
    // 桌面端通过文件监听来读取日志
    final file = File(path);
    if (!await file.exists()) {
      yield [];
      return;
    }
    final content = await file.readAsString();
    yield const LineSplitter().convert(content);
  }

  @override
  Stream<void> watchNetworkChanged() => _networkChangedController.stream;

  @override
  Future<void> resetTunnel() async {}

  BoxStatus _parseStatus(dynamic event) {
    debugPrint('sing-box 推送原始数据: $event');
    if (event is Map) {
      final status = event['status'] as String?;
      return switch (status) {
        'Started' => const BoxStarted(),
        'Starting' => const BoxStarting(),
        'Stopping' => const BoxStopping(),
        'Stopped' => const BoxStopped(),
        // 兼容小写
        'started' => const BoxStarted(),
        'starting' => const BoxStarting(),
        'stopping' => const BoxStopping(),
        'stopped' => const BoxStopped(),
        _ => const BoxStopped(),
      };
    }
    return const BoxStopped();
  }
}
