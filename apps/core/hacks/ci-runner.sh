#!/bin/bash
# 全量 CI（S1，docs/plan/S1-进化闭环.md §3.6）：
#   gofmt + 导出符号 doc comment 检查（Google style 基线，hacks/doccheck.sh）
#   go build ./cmd/... ./internal/...（契约：接口签名可编译）+ go test 同范围（主模块，apps/core）
#   注：不用 ./... —— deploy/Dockerfile.go 会被当 Go 源解析；-buildvcs=false（只读挂载无 git 状态）
#   + .venv/python/bin/python -m pytest（apps/ 下每个 python 项目；.venv + 自包含 uv python 树
#     由 evolve-driver syncVenvs 拷入 worktree；各出一份 JUnit XML）。
#     无 .venv 时的兜底口径见下方循环注释（无 pytest 用例→no_tests；有→镜像内置系统
#     python3-pytest 只跑含 def test_ 的文件；两者都不满足→失败）。
#
# 输入：$1 = task_no
# 输出：
#   JUnit XML → $CI_OUT_DIR/<task_no>-<target>.xml
#   stdout 末行 JSON 摘要（evolve-driver 解析）：
#   {"junit":"...","passed":N,"failed":M,"contract":"ok|skip|fail","ran":bool,"no_tests":[...]}
#   contract 三态（2026-12-10 修订）：
#     fail = 验证了但失败（gofmt/doccheck/go build/go test/pytest 任一红）；
#     skip = **没有任何可验证项**（无 go.mod 且无带测试的 python 项目）——不是失败，
#            evolve-driver 放行并留痕（ran=false + no_tests），避免外部 target 被误判；
#     ok   = 跑过验证且全绿。
#
# 运行环境：ci-runner 容器（deploy/Dockerfile.ci），仓库 worktree 挂 /work（只读）。
set -uo pipefail

TASK_NO="${1:?usage: ci-runner.sh <task_no>}"
REPO="${CI_REPO_DIR:-/work}"
OUT_DIR="${CI_OUT_DIR:-/cache/ci}"
mkdir -p "$OUT_DIR"

CONTRACT="ok"
FAILED=0
NO_TESTS=""
# RAN=1 表示本次真的跑过验证（go build/test 或 pytest）；全程一个验证都没跑 → contract=skip。
RAN=0

cd "$REPO"
# 主 Go 模块已迁 apps/core（2026-10-10 仓库重组）；worktree 内路径为 apps/core/go.mod
if [ -f apps/core/go.mod ]; then
  cd apps/core
  RAN=1
  # Google style 基线（2026-11-18 结构治理接入）：gofmt + 导出符号 doc comment。
  # 计入 contract（失败置 CONTRACT=fail），不进 go test 计数体系；存量已全量补齐（基线零告警）。
  echo ">>> gofmt -l cmd internal（格式基线）"
  if [ -n "$(gofmt -l cmd internal)" ]; then
    echo ">>> gofmt: 上述文件未格式化（契约失败）"
    FAILED=1
    CONTRACT="fail"
  fi
  echo ">>> hacks/doccheck.sh（导出符号 doc comment 基线）"
  if ! bash hacks/doccheck.sh; then
    FAILED=1
    CONTRACT="fail"
  fi
  echo ">>> go build ./cmd/... ./internal/... (contract: 接口签名可编译)"
  if go build -buildvcs=false ./cmd/... ./internal/...; then
    echo ">>> go test ./cmd/... ./internal/..."
    go mod download
    # gotestsum 自己跑 go test（-json 由它注入）；包路径作为参数传入（不能管道喂 stdin）
    if gotestsum --junitfile "$OUT_DIR/$TASK_NO-go.xml" -- -buildvcs=false ./cmd/... ./internal/...; then
      :
    else
      FAILED=1
    fi
  else
    FAILED=1
    CONTRACT="fail"
  fi
fi

cd "$REPO"
for d in "$REPO"/apps/*/; do
  [ -f "$d/pyproject.toml" ] || continue
  	# 无测试文件的项目跳过（pytest exit 5 = no tests collected，不算失败）
  	# 排除 .venv（宿主挂载场景下会误匹配 site-packages 测试）；
  	# -print -quit 首中即退，避免 grep -q 关管道 → find SIGPIPE → pipefail 误判
  	# 注：括号转义在 $( ) 内必须写 \( \)——\\( 会被解析成“转义反斜杠 + 裸左括号”
  	# 而报 syntax error（2026-09-30 实测：脚本在 python 环节前即中断，摘要 JSON 从未输出）。
  	if [ -z "$(find "$d" -name ".venv" -prune -o \( -name "test_*.py" -o -name "conftest.py" \) -print -quit 2>/dev/null)" ]; then
    echo ">>> $d: no tests, skip"
    continue
  fi
  name="$(basename "$d")"
  # .venv 缺失时的三档口径（与沙箱 pytest 口径一致，均留痕）：
  #   1) 项目里没有任何 pytest 可收集用例（无任何 def test_，含缩进类方法式；
  #      全是手工脚本）→ 等价 pytest exit 5：记入 no_tests，不计失败。
  #   2) 有 pytest 用例且系统 python3 自带 pytest（CI 镜像内置解释器）
  #      → 用系统 pytest 跑（pycraper 的测试自带依赖 stub，可离线收集/执行）；
  #        失败计 FAILED，未收集到用例（exit 5）记 no_tests。
  #   3) 有 pytest 用例、无 .venv、无系统 pytest → 无法验证 → 失败（不放行未验证的变更）。
  # “有无用例”与“能否执行”两个决策共用同一份 HERMETIC 收集结果（同一 find + grep
  # 口径，缩进类方法式 test 也算用例）：不得用另一套更窄的 grep 先短路，否则
  # “有用例但无 pytest”会被降级成 no_tests 放行（“测试没跑还全绿”）。
  if [ ! -x "$d/.venv/python/bin/python" ]; then
    HERMETIC=()
    while IFS= read -r tf; do
      grep -qE '^[[:space:]]*(async )?def test_' "$tf" || continue   # 无任何 test_ 的手工脚本排除
      # 注：不按“含 async def main”整文件排除——混写文件里的 test_* 是 hermetic 单测，
      # pytest 导入模块也不会执行 main（受 if __name__ == "__main__" 保护）。
      HERMETIC+=("$tf")
    done < <(find "$d" -name .venv -prune -o -name 'test_*.py' -print 2>/dev/null)
    if [ "${#HERMETIC[@]}" -eq 0 ]; then
      echo ">>> $name: no pytest tests (manual scripts only) → 记入 no_tests，不计失败" >&2
      NO_TESTS="$NO_TESTS $name"
      continue
    fi
    # 系统 pytest（镜像内置解释器，deploy/Dockerfile.ci 预装 python3-pytest/pydantic）。
    # 不用 uv 在线自举：/work 只读挂载下唯一可写的是 /cache/ci 卷，引导 venv 建在卷内
    # 会污染 JUnit XML 汇总的 glob（task_no-*.xml 同目录），且自举网络失败时行为不可控。
    if python3 -c 'import pytest' >/dev/null 2>&1; then
      echo ">>> python3 -m pytest $name（无 .venv，系统 pytest 兜底；只跑含 def test_ 的文件，纯手工脚本不收集）"
      RAN=1
      if (cd "$d" && PYTEST_ADDOPTS="-p no:cacheprovider" python3 -m pytest "${HERMETIC[@]}" --junitxml "$OUT_DIR/$TASK_NO-$name.xml" -q); then
        :
      else
        rc=$?
        if [ "$rc" -eq 5 ]; then
          echo ">>> $name: pytest collected 0 tests (exit 5) → 记入 no_tests，不计失败" >&2
          NO_TESTS="$NO_TESTS $name"
        else
          FAILED=1
        fi
      fi
    else
      echo ">>> $d: no .venv, cannot run python tests"
      FAILED=1
    fi
    continue
  fi
  	echo ">>> .venv/python/bin/python -m pytest $name"
  	RAN=1
  	SP="$(ls -d "$d"/.venv/lib/python3.*/site-packages 2>/dev/null | head -1)"
  	# PYTEST_ADDOPTS=-p no:cacheprovider：/work 是真只读挂载（2026-11 实测 CI 容器内
  	# .pytest_cache 写入报 Errno 30 Read-only file system），禁用 cacheprovider 避免尾写盘失败。
  	if (cd "$d" && PYTEST_ADDOPTS="-p no:cacheprovider" PYTHONHOME="$PWD/.venv/python" PYTHONPATH="$SP" .venv/python/bin/python -m pytest --junitxml "$OUT_DIR/$TASK_NO-$name.xml" -q); then
  		:
  	else
  		rc=$?
  		if [ "$rc" -eq 5 ]; then
  			# exit 5 = 未收集到用例（如 pycraper/tests/*.py 是手工脚本而非 pytest 用例）：
  			# 按本脚本约定不算失败，但必须留痕（摘要 no_tests + stderr），避免“测试没跑还全绿”。
  			echo ">>> $name: pytest collected 0 tests (exit 5) → 记入 no_tests，不计失败" >&2
  			NO_TESTS="$NO_TESTS $name"
  		else
  			FAILED=1
  		fi
  	fi
done

# 无可验证项（既无 go.mod 也无带测试的 python 项目）→ 明示留痕，摘要走 contract=skip。
if [ "$RAN" != "1" ] && [ "$CONTRACT" != "fail" ] && [ "$FAILED" != "1" ]; then
  echo ">>> 无任何可验证项（无 go.mod、无带测试的 python 项目）→ contract=skip（不是验证失败）" >&2
fi

# 汇总 JUnit（只统计叶子 testsuite，避免 gotestsum 嵌套重复计数）
CI_CONTRACT="$CONTRACT" CI_FAILED="$FAILED" CI_NO_TESTS="$NO_TESTS" CI_RAN="$RAN" python3 - "$OUT_DIR" "$TASK_NO" <<'PY'
import glob, json, os, sys
import xml.etree.ElementTree as ET
out_dir, task_no = sys.argv[1], sys.argv[2]
tests = failures = skipped = 0
files = []
for f in sorted(glob.glob(os.path.join(out_dir, task_no + "-*.xml"))):
    files.append(f)
    try:
        root = ET.parse(f).getroot()
    except ET.ParseError:
        continue
    for suite in root.iter("testsuite"):
        if suite.find("testsuite") is not None:
            continue  # 非叶子（汇总节点），跳过
        tests += int(suite.get("tests", "0"))
        failures += int(suite.get("failures", "0")) + int(suite.get("errors", "0"))
        skipped += int(suite.get("skipped", "0"))
ran = os.environ.get("CI_RAN") == "1"
if os.environ.get("CI_CONTRACT") == "fail" or os.environ.get("CI_FAILED") == "1":
    contract = "fail"      # 验证了但失败
elif not ran:
    contract = "skip"      # 没有任何可验证项（无配置/无测试）→ 不算失败
else:
    contract = "ok"
print(json.dumps({
    "junit": " ".join(files),
    "passed": tests - failures - skipped,
    "failed": failures,
    "contract": contract,
    "ran": ran,
    "no_tests": [x for x in os.environ.get("CI_NO_TESTS", "").split() if x],
}))
PY

exit "$FAILED"
