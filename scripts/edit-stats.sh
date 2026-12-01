#!/usr/bin/env bash
# scripts/edit-stats.sh — статистика ошибок инструмента edit по логу метрик.
#
# Источник: ~/.ollama/metrics/tools.jsonl (пишется инструментом edit;
# отключается OLLAMA_TOOL_METRICS=0, путь переопределяется
# OLLAMA_TOOL_METRICS_FILE=...).
#
# Использование:
#   scripts/edit-stats.sh                # весь лог
#   scripts/edit-stats.sh --days 7       # последние 7 дней
#   scripts/edit-stats.sh --file PATH    # конкретный лог
#   scripts/edit-stats.sh --json         # сырые агрегаты в JSON
set -euo pipefail

FILE="${OLLAMA_TOOL_METRICS_FILE:-$HOME/.ollama/metrics/tools.jsonl}"
DAYS=0
AS_JSON=0

while [ $# -gt 0 ]; do
    case "$1" in
        --file) FILE="${2:?путь к логу}"; shift 2 ;;
        --days) DAYS="${2:?число дней}"; shift 2 ;;
        --json) AS_JSON=1; shift ;;
        -h|--help) sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
        *) echo "неизвестный аргумент: $1" >&2; exit 2 ;;
    esac
done

command -v jq >/dev/null || { echo "нужен jq" >&2; exit 1; }
[ -f "$FILE" ] || { echo "нет лога метрик: $FILE"; exit 0; }

if [ "$DAYS" -gt 0 ]; then
    SINCE="$(date -d "-$DAYS days" +%Y-%m-%dT%H:%M:%S)"
else
    SINCE=""
fi

# Все записи, при желании — только за последние N дней.
RECORDS="$(jq -c --arg since "$SINCE" 'select($since == "" or .ts >= $since)' "$FILE")"
TOTAL="$(printf '%s\n' "$RECORDS" | jq -s 'length')"
if [ "$TOTAL" -eq 0 ]; then
    echo "записей нет ($FILE)"
    exit 0
fi

if [ "$AS_JSON" -eq 1 ]; then
    printf '%s\n' "$RECORDS" | jq -s '
        def errs: map(select(.outcome == "error"));
        def pct(a; b): if b == 0 then 0 else ((a * 1000 / b) | round) / 10 end;
        {
            total: length,
            by_outcome: (group_by(.outcome) | map({key: .[0].outcome, value: length}) | from_entries),
            error_codes: (errs | group_by(.code // "unknown") | map({key: .[0].code // "unknown", value: length}) | from_entries),
            by_model: (group_by(.model // "?") | map({
                key: (.[0].model // "?"),
                value: {
                    runs: length,
                    errors: (map(select(.outcome == "error")) | length),
                    error_rate_pct: pct((map(select(.outcome == "error")) | length); length)
                }
            }) | from_entries),
            whitespace_fallback: (map(select(.whitespace == true)) | length),
            inserts: (map(.inserts // 0) | add),
            edit_errors_rate_pct: pct((errs | length); length)
        }'
    exit 0
fi

echo "═══ edit: статистика ═══"
if [ -n "$SINCE" ]; then
    echo "лог: $FILE (с $SINCE)"
else
    echo "лог: $FILE (весь)"
fi
echo

printf '%s\n' "$RECORDS" | jq -sr '
    def pct(a; b): if b == 0 then "0" else ((a * 1000 / b) | round / 10 | tostring) end;
    . as $all
    | ([$all[] | select(.outcome == "error")]) as $err
    | ([$all[] | select(.outcome == "partial")]) as $part
    | "Вызовов edit: \($all | length), из них с ошибкой: \($err | length) (\(pct($err | length; $all | length))%), частичных: \($part | length)",
      "Вставок (insert_after/insert_before): \([$all[] | .inserts // 0] | add) | мягких совпадений (отступы/пробелы): \([$all[] | select(.whitespace == true)] | length)",
      "",
      "── коды ошибок ──",
      (if ($err | length) == 0 then "  (нет)" else
        ($err | group_by(.code // "unknown") | sort_by(-length)[]
         | "  \(.[0].code // "unknown" | . + (" " * (20 - (. | length))))  \(length)  \(pct(length; $err | length))%")
      end),
      "",
      "── по моделям ──",
      ($all | group_by(.model // "?") | sort_by(-length)[]
       | (.[0].model // "?") as $m
       | "  \($m): \(length) вызовов, \(([.[] | select(.outcome == "error")] | length)) ошибок (\(pct([.[] | select(.outcome == "error")] | length; length))%)"),
      "",
      "── восстановление после ошибки ──",
      ([$all[] | select(.path != null and .path != "")] as $p
       | ($p | group_by(.path)
          | map(select((map(select(.outcome == "error")) | length) > 0)
                | . as $runs
                | {path: .[0].path,
                   errors: (map(select(.outcome == "error")) | length),
                   recovered: (reduce $runs[] as $r ({prev: null, hit: 0};
                        if .prev == "error" and ($r.outcome == "ok" or $r.outcome == "partial") then {prev: $r.outcome, hit: (.hit + 1)}
                        else {prev: $r.outcome, hit: .hit} end) | .hit)})
          | sort_by(-.errors)) as $paths
       | if ($paths | length) == 0 then "  (ошибок на файлах не было)"
         else
           ($paths[] | "  \(.path): \(.errors) ошибок, выправлено со следующей попытки: \(.recovered)"),
           "",
           "  файлов с ошибками: \($paths | length), из них выправлено с 1-й повторной попытки: \([$paths[] | select(.recovered > 0)] | length)"
         end)
'
