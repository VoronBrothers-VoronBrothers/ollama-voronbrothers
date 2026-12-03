#!/usr/bin/env bash
# scripts/voron-fuzz.sh — ночная страховка от паник в агенте.
#
# Зачем: цель форка — многочасовая автономная работа агента без пользователя.
# Любой паника = потерянная сессия. Фазз-тесты гоняют функции, которые режут
# строки и историю сообщений, именно там, где такие паники и рождаются.
#
# Использование:
#   scripts/voron-fuzz.sh              # 60 с на каждый таргет
#   scripts/voron-fuzz.sh 300          # 300 с на каждый таргет (на ночь)
#
# Найденные падения складываются в agent/testdata/fuzz/<Target>/<hash> и
# затем воспроизводятся обычным `go test ./agent/` — то есть становятся
# постоянными регрессионными тестами.
set -uo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

PER_TARGET="${1:-60}"
CACHE_DIR="${FUZZ_CACHE_DIR:-$REPO/.cache/fuzz}"
mkdir -p "$CACHE_DIR"

TARGETS=(
  FuzzSpillToFile
  FuzzSpillPathFor
  FuzzTruncate
  FuzzSplitCompactionMessages
)

fail=0
for target in "${TARGETS[@]}"; do
  echo "▶ $target — ${PER_TARGET}s"
  if ! go test -run '^$' -fuzz "^${target}$" -fuzztime "${PER_TARGET}s" \
      -fuzzcachedir "$CACHE_DIR" ./agent/ 2>&1 | tail -20; then
    fail=1
    echo "❌ $target: найден новый вход, см. agent/testdata/fuzz/$target/"
  fi
done

if [ "$fail" -ne 0 ]; then
  echo
  echo "Есть находки. Починить, затем закоммитить corpus из agent/testdata/fuzz/."
  exit 1
fi

echo "✅ Все фазз-таргеты чисты (${PER_TARGET}s каждый)."
