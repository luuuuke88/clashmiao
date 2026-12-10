#!/usr/bin/env bash
# check-release-gates.sh — 发版闸门的静态检查：内核验证（kernel-verify.yml）必须是 Android 构建与发布的必需依赖。
#
#   tools/kernel/check-release-gates.sh          # 检查 .github/workflows/release.yml 与 ci.yml
#
# 检查内容（任何一条不满足都失败）：
#   1. release.yml 与 ci.yml 里有 kernel 作业，且是复用 kernel-verify.yml 的 reusable workflow 调用；
#   2. release.yml 的 android / macos / windows / linux 作业的 needs 均含 kernel；
#   3. release.yml 的 publish 作业 needs 齐备 quality / kernel / android / macos / windows / linux，
#      且它的 if 禁止含 always() 或 ||，仅以 && 明确要求全部 6 个前置 job result == 'success'；
#   4. ci.yml 的 build-android 作业 needs 含 kernel。
set -euo pipefail
ROOT="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
cd "$ROOT"
ruby -Ku -ryaml -e '
  def load(f) YAML.safe_load(File.read(f), aliases: true) end
  def needs(job) Array(job && job["needs"]) end
  bad = []
  rel = load(".github/workflows/release.yml")["jobs"]
  ci  = load(".github/workflows/ci.yml")["jobs"]
  { "release.yml" => rel, "ci.yml" => ci }.each do |name, jobs|
    k = jobs["kernel"]
    if k.nil? || k["uses"].to_s !~ /kernel-verify\.yml\z/
      bad << "#{name}: 缺少复用 kernel-verify.yml 的 kernel 作业"
    end
  end
  %w[android macos windows linux].each do |plat|
    bad << "release.yml: #{plat} 作业没有 needs kernel" unless needs(rel[plat]).include?("kernel")
  end
  required_pub = %w[quality kernel android macos windows linux]
  pub = rel["publish"] || {}
  pub_needs = needs(pub)
  required_pub.each do |dep|
    bad << "release.yml: publish 作业没有 needs #{dep}" unless pub_needs.include?(dep)
  end
  pub_if = pub["if"].to_s.strip
  expr = pub_if.sub(/\A\$\{\{\s*/, "").sub(/\s*\}\}\z/, "").strip
  bad << "release.yml: publish 的 if 不允许包含 always()" if expr.include?("always(") || expr.include?("always")
  bad << "release.yml: publish 的 if 不允许包含 || 宽松条件" if expr.include?("||")
  parts = expr.split("&&").map(&:strip).reject(&:empty?)
  required_pub.each do |dep|
    unless parts.include?("needs.#{dep}.result == \x27success\x27")
      bad << "release.yml: publish 的 if 缺少原子条件 needs.#{dep}.result == \x27success\x27"
    end
  end
  bad << "ci.yml: build-android 作业没有 needs kernel" unless needs(ci["build-android"]).include?("kernel")
  if bad.empty?
    puts "check-release-gates: 通过"
  else
    bad.each { |b| warn b }
    exit 1
  end
'
