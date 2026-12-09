import 'dart:convert';
import 'dart:io';

import 'package:clashmiao/core/box_service/box_providers.dart';
import 'package:clashmiao/core/box_service/stub_box_service.dart';
import 'package:clashmiao/core/logger/app_logger.dart';
import 'package:clashmiao/features/proxy/application/offline_proxy_groups_provider.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hooks_riverpod/hooks_riverpod.dart';

/// 订阅配置：自带一个叫 `proxy` 的 selector（运行时会被内核丢掉重建）。
final _profile = jsonEncode({
  'outbounds': [
    {
      'type': 'selector',
      'tag': 'proxy',
      'outbounds': ['hk', 'sg'],
    },
    {'type': 'vless', 'tag': 'hk'},
    {'type': 'vless', 'tag': 'sg'},
  ],
});

/// 内核编译出的运行时配置：主选择组 `select` + 自动选择组 `auto`。
final _runtime = jsonEncode({
  'outbounds': [
    {
      'type': 'selector',
      'tag': 'select',
      'outbounds': ['auto', 'hk', 'sg'],
      'default': 'auto',
    },
    {
      'type': 'urltest',
      'tag': 'auto',
      'outbounds': ['hk', 'sg'],
    },
    {'type': 'vless', 'tag': 'hk'},
    {'type': 'vless', 'tag': 'sg'},
  ],
});

class _ThrowingError {
  @override
  String toString() => throw StateError('toString failed');
}

void main() {
  late Directory dir;
  late String path;

  setUp(() async {
    dir = await Directory.systemTemp.createTemp('offline_groups');
    path = '${dir.path}/profile.json';
    await File(path).writeAsString(_profile);
  });

  tearDown(() => dir.delete(recursive: true));

  // 真机验收 BUG-1：离线分组取自订阅配置，tag（proxy）在运行时不存在。
  test('能编译时取运行时形态：分组 tag 与连接后内核报出的一致', () async {
    final groups = await loadOfflineGroups(
      path,
      compile: (_) async => _runtime,
    );
    expect(groups.map((g) => g.tag), ['select', 'auto']);
    expect(groups.first.selected, 'auto');
  });

  test('编译不可用 / 失败 / 为空：退回直接解析订阅配置', () async {
    expect((await loadOfflineGroups(path)).map((g) => g.tag), ['proxy']);
    expect(
      (await loadOfflineGroups(
        path,
        compile: (_) async => throw StateError('x'),
      )).map((g) => g.tag),
      ['proxy'],
    );
    expect(
      (await loadOfflineGroups(
        path,
        compile: (_) async => null,
      )).map((g) => g.tag),
      ['proxy'],
    );
  });

  test('编译失败：app.log 只有类型名，不带异常里的订阅地址 / 节点地址', () async {
    final records = <AppFailureRecord>[];
    debugAppFailureSink = records.add;
    addTearDown(() => debugAppFailureSink = null);

    final groups = await loadOfflineGroups(
      path,
      compile: (_) async => throw StateError(
        'dial node1.example.com:8443 via https://sub.example.com/a1b2c3 '
        'in /Users/someone/profile.json',
      ),
    );

    expect(groups.map((g) => g.tag), ['proxy'], reason: '仍退回解析订阅配置');
    expect(records, hasLength(1));
    final line = records.single.line;
    for (final secret in [
      'node1.example.com',
      '8443',
      'sub.example.com',
      'a1b2c3',
      'someone',
    ]) {
      expect(line, isNot(contains(secret)), reason: line);
    }
    expect(line, contains('[ERROR] proxy.offlineGroups.compile: StateError'));
  });

  test('编译抛出的异常连 toString 都会抛：日志不得影响退回解析订阅配置', () async {
    final groups = await loadOfflineGroups(
      path,
      compile: (_) async => throw _ThrowingError(),
    );
    expect(groups.map((g) => g.tag), ['proxy']);
  });

  test('runtimeConfigCompilerProvider 在桌面与移动端全平台启用，委托给 BoxService', () async {
    final container = ProviderContainer(
      overrides: [boxServiceProvider.overrideWithValue(StubBoxService())],
    );
    addTearDown(container.dispose);

    final compiler = container.read(runtimeConfigCompilerProvider);
    expect(compiler, isNotNull);
  });

  test('anytls 与 WireGuard endpoints 编译结果能正确解析出分组与节点类型', () async {
    final compiledAnyTLSAndWG = jsonEncode({
      'outbounds': [
        {
          'type': 'selector',
          'tag': 'select',
          'outbounds': ['auto', 'any-jp', 'wg-hk'],
          'default': 'auto',
        },
        {
          'type': 'urltest',
          'tag': 'auto',
          'outbounds': ['any-jp', 'wg-hk'],
        },
        {'type': 'anytls', 'tag': 'any-jp'},
      ],
      'endpoints': [
        {'type': 'wireguard', 'tag': 'wg-hk'},
      ],
    });
    final groups = await loadOfflineGroups(
      path,
      compile: (_) async => compiledAnyTLSAndWG,
    );
    expect(groups.map((g) => g.tag), ['select', 'auto']);
    final selectItems = {for (final i in groups.first.items) i.tag: i.type};
    expect(selectItems['any-jp'], 'anytls');
    expect(selectItems['wg-hk'], 'wireguard');
  });
}
