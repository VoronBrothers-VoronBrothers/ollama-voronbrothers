# VORON-RUNBOOK — сборка ollama/lama/bee, env и переключение llama.cpp

> Состояние на 31.12.2026: бинарники `0.40.26-voron-31122026`, активная сборка llama.cpp `~/.ollama/llama-b13792` (в `~/.ollama/env`). `LLAMA_CPP_VERSION` в репо (`b13665`) — только пин для CMake source-build, рантайм его не читает.

## 1. Чек-лист системы

| Путь | Назначение |
|---|---|
| `/usr/local/bin/{ollama,lama,bee}` | `ollama` — сервер + CLI/TUI; `lama [MODEL] [PROMPT…]` — TUI (`LAMA_MODEL` → первый аргумент → `ollama-model`); `bee` — под-агент |
| `/usr/local/bin/*.bak` | Бэкапы: `<имя>-<версия>.bak`, повторы — `-2`, `-3`… (откат, §5) |
| `/etc/systemd/system/ollama.service` | Сервер: `User=ollama`, `Restart=always`, `HOME=/home/voron`, `EnvironmentFile=/etc/ollama/env` |
| `/etc/ollama/env`, `~/.ollama/env` | Единая конфигурация всех переменных (§6) |
| `~/.ollama/llama-b13792` | Активная сборка llama.cpp (flat: `llama-server` + `libggml*.so`). Каталог задаётся `OLLAMA_WHERE_IS_MY_LLAMA_CPP` (§7). Каталогов `/usr/local/lib/ollama/{cuda_v13,…}` **нет** — юнит их не использует |

**Правило №1: `ollama`, `lama` и `bee` — всегда вместе** (один коммит, одна версия). Отдельный билд одного = второй устарел (прецедент 08.11.2026: PDF в `/add` работал в `ollama`, не в `lama`).

## 2. Версионирование

Формат: `<upstream>-voron-<DDMMYYYY>`. Пример текущей: `0.40.26-voron-31122026`.

- `voron-build.sh` сам берёт базу = max(последний `v*`-тег апстрима, база прошлого бина), дата — сегодня; база не должна уменьшаться.
- Ручной ldflags: `-X github.com/ollama/ollama/version.Version=$V` (без него клиент ругается `client version is 0.0.0`).
- GitHub Release: notes **по-английски**, заголовок тега `<upstream>-voron-<дата>`, и всегда строка про готовые llama.cpp-библиотеки (§7):
  ```markdown
  ### 🔄 Switching llama.cpp engines without rebuilding:
  You can use ready-made binaries from https://github.com/ggml-org/llama.cpp/releases — just point to them via:
  OLLAMA_WHERE_IS_MY_LLAMA_CPP=/path/to/your/build
  See VORON-RUNBOOK.md §7.
  ```

### 2.5 Merge с upstream: soft-fail парсеров

Форк сохраняет **soft-fail всегда** для битых qwen tool-call (`model/parsers/qwen3*.go`): непарсиемый tool-call → raw-текст в `content`, агент не умирает. При merge upstream (например, v0.40.23, soft-fail только без tools) **не переносить** hard-error: брать нашу ветку поведения, upstream-улучшения (helpers) совмещать. Источник истины — форковые `*SoftFail*` тесты; upstream-assert'ы `want an error` подстраивать под soft-fail. `voron-build.sh` прогоняет `go test ./model/parsers/` перед установкой.

## 3. Пересборка

Автомат: `scripts/voron-build.sh [новая-база]` — версия, сборка всех трёх (`-tags sqlite_fts5` для ollama/lama, без тега — для bee), бэкапы, атомарный `mv`, проверка. Ручной вариант для отладки:

```bash
ollama --version   # например 0.40.26-voron-31122026
cd /home/voron/VB-ollama/GitHub-Ollama/ollama-fork-our-fork
V=0.40.26-voron-$(date +%d%m%Y)
go build -tags sqlite_fts5 -ldflags "-X github.com/ollama/ollama/version.Version=$V" -o /tmp/ollama-patched .
go build -tags sqlite_fts5 -ldflags "-X github.com/ollama/ollama/version.Version=$V" -o /tmp/lama-patched ./lama/
go build -ldflags "-X github.com/ollama/ollama/version.Version=$V" -o /tmp/bee-patched ./bee/
# бэкап (версия из самого файла, не из имени) + mv, не cp — для каждого
sudo cp /usr/local/bin/ollama "/usr/local/bin/ollama-<версия>.bak" && sudo mv /tmp/ollama-patched /usr/local/bin/ollama && sudo chmod 755 /usr/local/bin/ollama
# аналогично lama и bee
```

- `mv`, а не `cp`: на занятом бинарнике `cp` — «Текстовый файл занят»; `mv` меняет inode, живые процессы продолжают старый без рестарта.
- Повтор версии бэкапа → `-2`, `-3`… Старые `-dup-HHMM` имена мигрируются: `scripts/voron-build.sh --fix-backup-names`.
- CGO нужен (`go-sqlite3`, `x/mlxrunner`); Go 1.26. `CGO_ENABLED=0` упадёт на `x/mlxrunner`.
- Сервер/TUI перезапускать после замены **не обязательно**: следующий старт подхватит новый бинарник (TUI — self-restart/новое окно).

## 4. Проверка

```bash
ollama --version   # сервер покажет СТАРУЮ версию (старый inode) — нормально; "client version is <новая>" = файл на месте
lama --version    # сразу покажет новую
ls -la /usr/local/bin/{ollama,lama,bee}*   # бэкапы + время новых файлов
```

Живая фича TUI — в живом окне: `/add file.pdf` → текст через `pdftotext` (`sudo apt install poppler-utils`).

## 5. Откат

```bash
ls -1t /usr/local/bin/{ollama,lama,bee}-*.bak   # <версия> из файла бэкапа, номер -2/-3 — в ls
sudo cp /usr/local/bin/ollama-<версия>.bak /usr/local/bin/ollama && sudo chmod 755 /usr/local/bin/ollama
# аналогично lama и bee
```
Живые процессы держат старый inode; откат подхватится при следующем старте.

## 6. Конфигурация: `~/.ollama/env` > process env > `/etc/ollama/env`

Приоритет — канонический (`envconfig.Var()` / `SourceOf()`). **Единственный реестр** — `envconfig/registry.go` (`VarSpec`: имя, секция, описание, образец, комментарий). Из него генерируются `AsMap()` (TUI/CLI), справочник `EnvFileTemplate()` и порядок TUI. Новую переменную добавлять **только** туда — `envconfig/reference_template_test.go` падает при расхождении.

### Добавление глобальной переменной (чек-лист)

1. **Один `spec(...)` в `envconfig/registry.go`** в правильной секции. Это автоматически включает её в **TUI → Service (пункт меню 3) → Effective env vars (подпункт 2)**: таблица строится из `Specs()`, поэтому отдельная регистрация в меню не нужна (проверено в `cmd/tui/tui.go`: `case 2: m.envLines = effectiveEnvVarLines()`, построенной из `Specs()`).
2. **Активная строка `KEY=VALUE` в ОБОИХ env-файлах** (`~/.ollama/env` — высший приоритет; `/etc/ollama/env` — слой systemd). Только VarSpec без активных копий ≠ закончено. Проверка: `grep -c KEY ~/.ollama/env /etc/ollama/env` — в каждом ≥1.
3. Пересборка всех трёх бинарников (§3), проверка в Effective env vars: значение + победитель `[~/.ollama/env]` / `[process env]` / `[/etc/ollama/env]` / `[default]`.
4. Никаких объявлений в `.bashrc`/`.zshrc` или systemd drop-in'ах — TUI их не видит.

Чтение: serve — `EnvironmentFile=/etc/ollama/env`; TUI/lama — Go-fallback `envconfig.Var()` на пустом process-env (кэш на процесс, тесты `envconfig/config_file_test.go`). `LD_LIBRARY_PATH` и `PATH` остаются только в юните — линковщик читает их до Go-кода.

Bool-переменные (`envconfig.BoolWithDefault`): вкл = `1`/`t`/`true`, выкл = `0`/`f`/`false`/`off`; `on`/`yes` — не распознаются → дефолт. Нераспознанная строка → дефолт (раньше — молча `true`).

### Активные значения (31.12.2026, сверено с файлами)

| Переменная | Значение | Где активно | Назначение |
|---|---|---|---|
| `OLLAMA_HOST` | `0.0.0.0:11434` | `/etc` | слушать все интерфейсы |
| `OLLAMA_MAX_LOADED_MODELS` / `OLLAMA_NUM_PARALLEL` | `2` / `1` | `/etc` | лимиты VRAM и параллелизм |
| `OLLAMA_PROVIDERS_CONFIG` | `/home/voron/.ollama/providers.json` | `/etc` | внешние провайдеры (нужны ACL на `~/.ollama` для юзера `ollama`) |
| `OLLAMA_MODELS` | `/usr/share/ollama/.ollama/models` | `/etc` | путь моделей (фиксирован в юните через `HOME`) |
| `LAMA_MODEL` | `fox-glimmer-view` | `~/.ollama` | дефолтная модель TUI; в `/etc` — `lama` (переопределяется user-файлом) |
| `BEE_AGENT_MODEL` | `deepseek/deepseek-v4.1-flash-1214` | `~/.ollama` | «мозг» `bee`; единая точка `envconfig.BeeBrain()`, отдельно от `LAMA_MODEL` |
| `OLLAMA_KEEP_ALIVE` | `180m` | `~/.ollama` | выгрузка модели из VRAM |
| `OLLAMA_KV_CACHE_TYPE` / `OLLAMA_FLASH_ATTENTION` | `q4_1` / `1` | `~/.ollama` | KV + FA (5060 Ti); KV — fallback для моделей без `PARAMETER kv_cache_type_k/v`; `ollama list/ps` показывают K/V-колонки |
| `OLLAMA_DEBUG` / `OLLAMA_DEBUG_LOG_REQUESTS` | `0` / `0` | `~/.ollama` | диагностика выключена |
| `OLLAMA_WHERE_IS_MY_LLAMA_CPP` | `/home/voron/.ollama/llama-b13792` | `~/.ollama` | активная сборка llama.cpp (§7) |
| `OLLAMA_AGENT_DISABLE_WEBSEARCH` | `1` | `/etc` | web-инструменты агента выкл — поиск через скилл `webq` |
| `OLLAMA_AGENT_DISABLE_DELEGATE` | `1` | `~/.ollama` | delegate (sub-agent) выкл |
| `OLLAMA_AGENT_TOOL_ALARM` / `OLLAMA_AGENT_TOOL_HIBERNATE` | `0` / `0` | `~/.ollama` | переключатели `alarm` / `hibernate` (дефолт вкл); в `/etc` — `1` (переопределяются) |
| `OLLAMA_AGENT_TOOL_SEARCH_FILES` / `OLLAMA_AGENT_SEARCH_FILES_DEFAULT_LIMIT` | `0` / `25` | `~/.ollama` | `search_files` (rg) выкл; дефолтный `limit` при отсутствии от модели; per-call `limit`/`offset` переопределяют, `0` в инструменте → fallback 25 |
| `OLLAMA_AGENT_MAX_HISTORY_IMAGES` | `500` (дефолт кода 8, `0`=выкл) | `~/.ollama` | image flood guard: только последние N img-сообщений истории; старые → `[image removed from history]` (инцидент 2026-12-09) |
| `OLLAMA_AGENT_EST_IMAGE_TOKENS` | `512` | `~/.ollama` | flat charge на картинку для оценки авто-компакта; preflight/post-compaction budget — только текст |
| `OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT` | `1` | `~/.ollama` | предупреждение о скором компакте (за ~8k до порога), раз в эпизод |
| `OLLAMA_AGENT_STALL_TIMEOUT_SEC` / `OLLAMA_AGENT_STALL_RETRIES` | `600` / `2` | `~/.ollama` | idle-watchdog стриминга `/api/chat`; таймер перезапускается на каждом чанке; отмена юзера/TUI — не ретрай |
| `OLLAMA_AGENT_TOOL_VIEW_VIDEO` / `OLLAMA_AGENT_VIDEO_FPS` / `OLLAMA_AGENT_VIDEO_DURATION_SEC` | `1` / `5` / `2` | оба | `view_video`: ffmpeg x11grab или файл, mtmd `input_video`; только модели с capability `video` |
| `OLLAMA_AGENT_TOOL_CLICK` / `OLLAMA_AGENT_TOOL_POINTER` | `0` / `0` | оба | `screenshot`/`zoom`/`click` и `focus_window`/`hover`/`type`/`key`/`scroll`/`drag` (дефолт вкл); координаты нормализованные, пересчёт только в коде; text-only модели не получают |
| `OLLAMA_SWA_FULL` | `1` | `~/.ollama` | `--swa-full` для llama-server: полный sliding-window KV (обход llama.cpp#21831) |
| `OLLAMA_ENGRAM_EMBED_LAZY_MODE_ENABLED` | `1` | `~/.ollama` | `--lazy-mode on` для engram/PLE (Qwen4 и др.); `-ot …=CPU` не добавляется — ломает `--fit` |
| `GGML_CUDA_DISABLE_GRAPHS` | `1` | только `/etc` | выключить CUDA graphs (обход Xid 8 / `CUDA error: the launch timed out` на sm_120) |
| `OLLAMA_AGENT_COMPACT_AT_TOKENS` / `OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM` / `OLLAMA_AGENT_SCREENSHOT_MAX_DIM` / `OLLAMA_AGENT_ZOOM_MAX_DIM` / `OLLAMA_AGENT_CLICK_VERIFY` / `OLLAMA_AGENT_CLICK_FOCUS_FIRST` / `OLLAMA_AGENT_CLICK_SETTLE_MS` / `OLLAMA_AGENT_HOVER_SETTLE_MS` | — (дефолты кода) | нигде активно | `150000` / `1568` / `1920` / `1920` / `1` / `1` / `400` / `400` |
| `LLAMA_ARG_BATCH` / `LLAMA_ARG_UBATCH` | — (дефолты кода 2048/512) | нигде активно | sample в реестре `1024` / `256` (короче ядра GPU — защита от watchdog-убийств) |

После правки `/etc/ollama/env`: `sudo systemctl daemon-reload && sudo systemctl restart ollama` (TUI — следующий старт/self-restart). Разовый override: `LAMA_MODEL=xyz lama`, `OLLAMA_HOST=127.0.0.1:11435 ollama serve`.

## 7. Переключение сборки llama.cpp (без пересборки Go)

Готовые релизы: https://github.com/ggml-org/llama.cpp/releases. Укажите путь в `OLLAMA_WHERE_IS_MY_LLAMA_CPP`:

```bash
OLLAMA_WHERE_IS_MY_LLAMA_CPP=/home/voron/.ollama/llama-b13792   # актуально, ~/.ollama/env
```

Это **не** §3: меняется только каталог с `llama-server` + `*.so` (flat-структура, как в стандартном `/usr/local/lib/ollama`). Код — `ml/path.go`: если var задан абсолютным путём, каталог — первый кандидат; при отсутствии/невалидном — автодетект. Приоритет: `~/.ollama/env` > process env (включая systemd из `/etc`).

1. Новая сборка → любой каталог с абсолютным путём.
2. Каталог читаем юзером `ollama`: `chmod o+x` на каждое звено цепочки `/home/voron/...` (+ `o+r` на сам env-файл). Юнит содержит `HOME=/home/voron`, поэтому демон читает домашний файл.
3. Записать в `~/.ollama/env` (высший приоритет) или `/etc/ollama/env`.
4. `sudo systemctl restart ollama`.
5. Проверка: `ps aux | grep llama-server` — бинарник из нового каталога (прогнать чат, если модель не загружена).

`LD_LIBRARY_PATH` менять **не надо**: `llama-server` имеет `RUNPATH=$ORIGIN` (проверено `readelf -d`). `LLAMA_CPP_VERSION` (`b13665`) — только CMake-пин для source-build (`cmake -B build .`); перед source-build синхронизировать со значением активной переменной, при переключении — не трогать.

Откат: `sudo sed -i '/^OLLAMA_WHERE_IS_MY_LLAMA_CPP=/d' ~/.ollama/env /etc/ollama/env; sudo systemctl restart ollama`.

## 8. Краткая история (только вехи, без мёртвых ссылок)

- 08.11.2026 — добавлен `lama`; `/add` — PDF (pdftotext). Отсюда правило «всегда все бинарники».
- 10.11.2026 — единый `/etc/ollama/env`; drop-in'ы удалены; envconfig-fallback для TUI.
- 22.11.2026 — переключение сборок починено: var в `/etc/ollama/env` + права `o+x` по цепочке пути для юзера `ollama`.
- 29.11–31.12.2026 — v0.40.23–v0.40.26, активная сборка `llama-b13792`; регистрация глобальных переменных — только через `envconfig/registry.go` + оба env-файла (см. §6).
