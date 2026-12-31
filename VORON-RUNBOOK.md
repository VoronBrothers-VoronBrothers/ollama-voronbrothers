# VORON-RUNBOOK — сборка/пересборка ollama + atomарная замена бинарников

## 1. Что должно быть в системе (чек-лист)

| Путь | Назначение |
|---|---|
| `/usr/local/bin/ollama` | Основной бинарник: сервер (`serve`) + CLI/TUI (chat, `/add`, RAG и т.д.) |
| `/usr/local/bin/lama` | Быстрый запуск TUI: `lama [MODEL] [PROMPT...]`. Модель берётся из env `LAMA_MODEL`, иначе первый аргумент, fallback `ollama-model`. Entry point — `./lama/` в репо. |
| `/usr/local/bin/*.bak` | Бэкапы старых бинарников: `ollama-<версия>.bak`, при повторе — `-2.bak`, `-3.bak` (откат) |
| `/etc/systemd/system/ollama.service` | Сервер (User=ollama, Restart=always); env — через `EnvironmentFile=` + LD_LIBRARY_PATH |
| `/etc/ollama/env` | **Единая конфигурация** всех переменных (serve и TUI), см. §6 |
| `/usr/local/lib/ollama/{cuda_v13,cuda_v12,vulkan}` | Библиотеки llama.cpp для 5060 Ti (sm_120 — только в cuda_v13, она ПЕРВАЯ в LD_LIBRARY_PATH). Каталог переключается через `OLLAMA_WHERE_IS_MY_LLAMA_CPP`, см. §8 |

**Правило №1: `ollama` и `lama` — всегда пара.** Собираются из одного коммита с одной строкой версии.
Если пересобрал один без второго — второй устарел (прецедент 08.11.2026: PDF в `/add` работал
в `ollama`, но не в `lama`).

## 2. Версионирование (ldflags)

Формат: `<upstream-версия>-voron-<DDMMYYYY>`. Пример: `0.40.12-voron-08112026`.

**Правило для описаний GitHub Release:**
- Описание (notes) релиза пишем **на английском языке**, даже если общение идёт по-русски
- Пример: `## Release 0.40.21-voron-08122026`, bullet-пункты изменений тоже на английском
- Заголовок тега при этом уже сам по себе латиницей: `<upstream>-voron-<date>`
- **Всегда добавляйте строку про возможность использовать готовые llama.cpp бинарники** (см. §8):
  ```
  ### 🔄 Switching llama.cpp engines without rebuilding:
  You can use ready-made binaries from https://github.com/ggml-org/llama.cpp/releases — just point to them via the environment variable:
  OLLAMA_WHERE_IS_MY_LLAMA_CPP=/path/to/your/build
  See VORON-RUNBOOK.md §8 for details on how this works.
  ```

Правила определения версии:
1. `ollama --version` → текущий номер (например `0.40.11-voron-09102026`).
2. **Версия не должна уменьшаться.** Новое число ≥ предыдущего.
3. Была работа с upstream (merge/pull) → брать версию из upstream.
4. Просто патчим свой код без изменения upstream-базы → то же базовое число, меняем только дату в суффиксе.
5. Суффикс: `-voron-` + текущая дата `DDMMYYYY`.

Это позволяет отличить свой билд от чужого и видеть дату сборки с базовым upstream.

## 2.5 Политика merge с upstream: soft-fail парсеров

**Правило (решение от 2026-12-17, merge v0.40.23):** форк сохраняет **soft-fail ВСЕГДА**
для битых qwen tool-call (`model/parsers/qwen3coder.go`, `qwen35.go`, `qwen3.go`):
непарсиемый tool-call никогда не возвращает ошибку — raw-текст уходит в content,
агент живёт. При merge с upstream НЕ переносить hard-error поведение.

- Upstream #20597 (v0.40.23) делает soft-fail **только без tools** (`len(p.tools)==0`),
  с tools — `return err`. Нас это **не касается**: в форке soft-fail и с tools тоже
  (коммит `6205159db`, политика «агент не должен умирать посреди хода»).
- При конфликте в этих файлах: брать **нашу** ветку (HEAD) для поведения с tools,
  upstream-улучшения (helpers, spaceBefore/spaceAfter) — совмещать, не отбрасывать.
- Тесты: форковые `*SoftFail*` тесты — источник истины; upstream-assert'ы вида
  `want an error` подстраивать под soft-fail, не наоборот.
- Если upstream принципиально поменяет эту область — обсуждать с пользователем,
  молча не принимать его сторону.

## 3. Пересборка (проверенный цикл)

**Автомат:** `scripts/voron-build.sh [новая-база]` делает всё ниже сам — версию,
сборку обоих бинарников, бэкапы и атомарную замену. Ручной вариант для отладки:

```bash
# Шаг 1: узнать текущую версию (оба бинарника!)
ollama --version && lama --version   # → например "0.40.12-voron-07112026"

cd /home/voron/Документы/VB-ollama/GitHub\ Ollama\ кастомный\ бинарник/ollama\ fork\ our\ fork
V=0.40.12-voron-$(date +%d%m%Y)   # базовое число по §2, НЕ ниже текущего

# Шаг 2: собрать ОБА бинарника (tags sqlite_fts5 обязателен — RAG-индекс internal/knowledge)
go build -tags sqlite_fts5 -ldflags "-X github.com/ollama/ollama/version.Version=$V" -o /tmp/ollama-patched .
go build -tags sqlite_fts5 -ldflags "-X github.com/ollama/ollama/version.Version=$V" -o /tmp/lama-patched ./lama/

# Шаг 3: бэкап + установка (mv, не cp!) — ОБА файла
sudo cp /usr/local/bin/ollama "/usr/local/bin/ollama-$(olla-old-version).bak" && sudo mv /tmp/ollama-patched /usr/local/bin/ollama && sudo chmod 755 /usr/local/bin/ollama
sudo cp /usr/local/bin/lama   "/usr/local/bin/lama-$(lama-old-version).bak"   && sudo mv /tmp/lama-patched   /usr/local/bin/lama   && sudo chmod 755 /usr/local/bin/lama
```

Важно:
- **`mv`, а не `cp`** — на занятом бинарнике cp даёт «Текстовый файл занят». `mv` атомарно меняет inode; текущие процессы (сервер, TUI) продолжают работать со старым inode без перезапуска.
- **ldflags обязателен** — без него клиент ругается «client version is 0.0.0».
- **Бэкап перед заменой каждого файла**, имя = полная версия, **вшитая в сам файл**
  (`strings binary | grep -oE '[0-9]+\.[0-9]+\.[0-9]+-voron-[0-9]{8}'`), а не взятая из имени.
  Если бэкап этой версии уже есть — добавляется номер: `ollama-<версия>-2.bak`, `-3.bak`, …
  (старый вариант `-dup-HHMM` упразднён: имена раздувались до нечитаемых).
- **Починить имена старых бэкапов**: `scripts/voron-build.sh --fix-backup-names`
  (мигрирует `-dup-HHMM`-имена в нумерацию, версию берёт из самого файла).
- **CGO: нужен** (go-sqlite3, x/mlxrunner — mlx-c из хедеров репо). `CGO_ENABLED=0` упадёт на `x/mlxrunner`. Go: apt `golang-go` (1.26).
- Сервер (`ollama serve`) и TUI перезапускать после замены **не обязательно**: следующий старт подхватит новый бинарник. Для TUI — обычный self-restart / новое окно konsole.

## 4. Проверка после замены

```bash
ollama --version   # сервер ответит СТАРОЙ версией (работает со старым inode) — это нормально;
                   # предупреждение "client version is <новая>" подтверждает, что файл на месте
lama --version     # lama не поднят процессом → сразу покажет новую версию
ls -la /usr/local/bin/ollama* /usr/local/bin/lama*   # бэкапы + размеры/время новых файлов
```

Если менялась фича TUI — проверить в живом окне (self-restart TUI): например, `/add file.pdf` →
текст через pdftotext (нужен `poppler-utils`, ставится: `sudo apt install poppler-utils`).

## 5. Откат

```bash
# любой из бинарников обратно на записанный бэкап:
# <версия> — та, что вшита в бэкап; номер суффикса (-2/-3) смотри в ls:
ls -1t /usr/local/bin/ollama-*.bak /usr/local/bin/lama-*.bak
sudo cp /usr/local/bin/ollama-<версия>.bak /usr/local/bin/ollama && sudo chmod 755 /usr/local/bin/ollama
sudo cp /usr/local/bin/lama-<версия>.bak   /usr/local/bin/lama   && sudo chmod 755 /usr/local/bin/lama
```

Живой сервер/ TUI откат не требуют — они держат старый inode; новый (откаты) подхватится при следующем старте.

## 6. Конфигурация: единый файл `/etc/ollama/env`

**Одна точка правды для ВСЕХ переменных** (serve + TUI/lama): `/etc/ollama/env`.
Формат `KEY=VALUE`, комментарии строкой с `#`. Канонический приоритет
(коммит d3e3b96a5): **`~/.ollama/env` > process env > `/etc/ollama/env`**
(`envconfig.Var()`; источник победителя — `envconfig.SourceOf()`, виден в TUI).

**Где объявлены переменные (код):** единственный реестр — `envconfig/registry.go`
(`VarSpec`: имя, секция, описание, образец, комментарий, значение, ОС-исключения).
Из него генерируются: `AsMap()` (TUI/CLI), текст справочника
(`EnvFileTemplate()` → `/etc/ollama/env` и `~/.ollama/env`) и порядок строк в
TUI. Новую переменную добавлять ТОЛЬКО туда; отдельные списки не заводить —
`envconfig/reference_template_test.go` падает при расхождении.

**RULE (added 2026-12-06, дублируется в шапке генерируемого справочника):**
новою глобальную переменную registering'им ОДИН раз как `VarSpec` в
`envconfig/registry.go`, затем АКТИВНАЯ копия — В ОБИХ env-файлах:
`~/.ollama/env` (user reference, высший приоритет) и `/etc/ollama/env`
(системный слой, читается демоном через `EnvironmentFile=`).
Никаких объявлений в `.bashrc`/`.zshrc` и systemd drop-in'ах — эти слои
TUI не видит (прецедент 10.11: LAMA_MODEL жила в zshrc). Verify it took
effect: **TUI → Service (пункт меню 3) → Effective env vars (подпункт 2)** —
каждая зарегистрированная переменная обязана отображаться там с effective
значением и слоем-победителем (`[~/.ollama/env]` / `[process env]` /
`[/etc/ollama/env]` / `[default]`).

**RULE (added 2026-12-10, image flood guard):** «во все файлы в системе которые
отвечают за переменные оллама» = ОДИН и тот же VarSpec в `envconfig/registry.go`
+ АКТИВНАЯ строка `KEY=VALUE` (или commented-reference для serve-слоя) В ОБИХ:
`~/.ollama/env` И `/etc/ollama/env` + строка в таблице §6 этого RUNBOOK.
Переменная, добавленная только как VarSpec без активных копий, НЕ считается
законченной (прецедент 10.12: OLLAMA_AGENT_MAX_HISTORY_IMAGES сначала попал
только в registry). Verify: `grep -c KEY ~/.ollama/env /etc/ollama/env` —
в каждом ≥1.

Как читается:
- **serve** — через `EnvironmentFile=/etc/ollama/env` в юните;
- **TUI/lama и всё вне systemd** — Go-fallback: `envconfig.Var()` при пустом
  process-env смотрит `/etc/ollama/env` + `~/.ollama/env` (кэш на процесс,
  тесты: `envconfig/config_file_test.go`).
- **TUI: Service → Effective env vars** — таблица всех переменных с effective-
  значениями и меткой победившего слоя (`[~/.ollama/env]`, `[process env]`,
  `[/etc/ollama/env]`, `[default]`); служит для проверки, какой слой реально
  действует. Значения — для текущего процесса TUI; демон держит свои до рестарта.

**Исключение:** `LD_LIBRARY_PATH` остаётся в юните (`Environment=`) — его читает
динамический линковщик ДО запуска Go кода, в файл переносить нельзя.
В юните также только `PATH`. Все `.d/*.conf` drop-in'ы удалены 10.11.2026
(бэкап: `env-migration-backup/dropins-20261110.tar`).

Содержимое (по состоянию на 28.11.2026):
| переменная | значение | назначение |
|---|---|---|
| OLLAMA_KEEP_ALIVE | 20m | выгрузка модели из VRAM |
| OLLAMA_KV_CACHE_TYPE / OLLAMA_FLASH_ATTENTION | q4_1 / 1 | KV cache + FA (5060 Ti). KV = **fallback** для моделей без `PARAMETER kv_cache_type_k/v` в Modelfile (per-model приоритетнее); `ollama list/ps` показывают K/V-колонки |
| OLLAMA_HOST | 0.0.0.0:11434 | слушать все интерфейсы |
| OLLAMA_MAX_LOADED_MODELS / OLLAMA_NUM_PARALLEL | 2 / 1 | лимиты VRAM и параллелизм |
| OLLAMA_PROVIDERS_CONFIG | /home/voron/.ollama/providers.json | внешние провайдеры (нужны ACL на ~/.ollama для юзера ollama) |
| LAMA_MODEL | ollama-model | дефолтная модель TUI `lama` |
| BEE_AGENT_MODEL | (обязательна, встроенного дефолта нет) | «мозг» под-агента `bee`/`delegate`; единая точка — `envconfig.BeeBrain()`, отдельно от LAMA_MODEL |
| OLLAMA_AGENT_DISABLE_WEBSEARCH | 1 | web-инструменты агента выкл — поиск через скилл webq |
| OLLAMA_AGENT_TOOL_ALARM | 1=вкл, 0=выкл (дефолт вкл) | переключатель инструмента `alarm` (будильник: отложенное сообщение модели себе); `1`=включено, `0`=выключено |
| OLLAMA_AGENT_TOOL_HIBERNATE | 1=вкл, 0=выкл (дефолт вкл) | переключатель инструмента `hibernate` (гибернация: освобождение VRAM/RAM + автопробуждение через detached watcher, снапшоты в ~/.ollama/hibernate, отмена `ollama hibernate-cancel`); `1`=включено, `0`=выключено |
| OLLAMA_AGENT_TOOL_SEARCH_FILES | 1=вкл, 0=выкл (дефолт вкл) | переключатель инструмента `search_files` (rg по файлам); `0`=инструмент не регистрируется; активная копия в обоих env-файлах |
| OLLAMA_AGENT_SEARCH_FILES_DEFAULT_LIMIT | 25 (дефолт) | дефолтный `limit` для `search_files`, когда модель не передала `limit`; per-call `limit`/`offset` переопределяют; 0 в инструменте → fallback 25; активная копия в обоих env-файлах |
| OLLAMA_AGENT_MAX_HISTORY_IMAGES | 8 (дефолт), 0=выкл | image flood guard: картинки view_image хранятся только у последних N img-сообщений истории, старые → маркер `[image removed from history]`; защита от re-encode исторических картинок llama.cpp mtmd при cache miss (инцидент 2026-12-09); активная копия в обоих env-файлах |
| OLLAMA_AGENT_EST_IMAGE_TOKENS | 512 (дефолт), 0=выкл | flat per-image token charge for the auto-compaction estimate (инцидент 2026-12-10: images were fully ignored, so a ~57k text estimate hid a real ~104k prompt and compaction fired too late); preflight/post-compaction budget checks stay TEXT-only |
| OLLAMA_AGENT_COMPACT_AT_TOKENS | 150000 (активно; дефолт кода 0=выкл) | absolute ceiling for auto-compaction: fires at min(tier fraction * ctx window, ceiling). Tier math on 210k allows ~199k — too high for multimodal prefill with images (инцидент 2026-12-10: re-eval stalls → HTTP 500); tool budgets + TUI indicator clamp in lockstep; active copy в обоих env-файлах |
| OLLAMA_AGENT_STALL_TIMEOUT_SEC | 600 (дефолт), 0=выкл | idle watchdog for streaming /api/chat: cancel a request silent this long, then retry; timer restarts on every chunk so only true silence trips it; user/TUI cancels never retried |
| OLLAMA_AGENT_STALL_RETRIES | 2 (дефолт), 0=выкл | how many times Client.Chat resends an attempt that stalled or died with transport/5xx error BEFORE any chunk was delivered |
| OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM | 1568 (дефолт), 0=оригинал | downscale view_image attachments: longest side capped, re-encoded JPEG q85 when smaller; bounds vision tokens + mtmd encode time for big screenshots on long runs; per-call override `preserve=true`/`max_dim`, результат — исходный/представленный размер + scale |
| OLLAMA_AGENT_TOOL_CLICK | 1=вкл, 0=выкл (дефолт вкл) | переключатель `screenshot`/`zoom`/`click` (vision-модели + xdotool в PATH): координаты нормализованные (x_norm/y_norm 0..1), пересчёт в пиксели — только в коде (xdotool getdisplaygeometry), downscale не ломает клики; `click` требует одобрения (scope=точные координаты+кнопка), после клика — verify-скриншот |
| OLLAMA_AGENT_SCREENSHOT_MAX_DIM | 1920 (дефолт), 0=native | cap longest side of `screenshot` (ffmpeg x11grab PNG); 1920 = native 1920x1080; клики нормализованные, cap не влияет на точность |
| OLLAMA_AGENT_ZOOM_MAX_DIM | 1920 (дефолт), 0=без cap | cap longest side of `zoom` crops (свежий native crop, upscale 1–4) |
| OLLAMA_AGENT_CLICK_VERIFY | 1 (дефолт), 0=выкл | свежий скриншот после `click` для проверки реакции UI; при отсутствии реакции — повторный zoom+click |
| OLLAMA_AGENT_CLICK_SETTLE_MS | 400 (дефолт) | пауза после xdotool click перед verify-скриншотом |
| OLLAMA_AGENT_TOOL_POINTER | 1=вкл, 0=выкл (дефолт вкл) | переключатель `focus_window`/`windows`/`hover`/`type`/`key`/`scroll`/`drag` (vision/video-модели + xdotool/wmctrl): фокус окна, hover-превью, ввод, хоткеи, прокрутка, drag; координаты нормализованные, пересчёт только в коде; text-only модели не получают (не видят экран) |
| OLLAMA_AGENT_CLICK_FOCUS_FIRST | 1 (дефолт), 0=выкл | `click` фокусирует окно под точкой (wmctrl -lG) перед кликом — клик по фону не промахивается |
| OLLAMA_AGENT_HOVER_SETTLE_MS | 400 (дефолт) | пауза после mousemove перед hover-превью скриншотом |
| OLLAMA_AGENT_TOOL_VIEW_VIDEO | 1=вкл, 0=выкл (дефолт вкл) | переключатель инструмента `view_video` (Glimmer 1.5 video): реальный mtmd video input llama.cpp (`input_video` base64, ffmpeg/ffprobe декод, `--video-fps`); запись экрана ffmpeg x11grab или файл по пути; регистрируется только для моделей с capability `video` (vision projector + ffmpeg в PATH), как view_image скрыт для не-визионных; только последний ролик в контексте; активная копия в обоих env-файлах |
| OLLAMA_AGENT_VIDEO_FPS | 5 (дефолт) | fps записи view_video; llama.cpp mtmd ресемплит на сервере к `--video-fps` |
| OLLAMA_AGENT_VIDEO_DURATION_SEC | 2 (дефолт) | длительность записи экрана view_video в секундах (1.5–2с → 6–10 кадров) |
| OLLAMA_ENGRAM_EMBED_LAZY_MODE_ENABLED | 1=вкл (дефолт выкл) | lazy-чтение engram/PLE (per_layer_token_embd) с SSD: llama-server получает `--lazy-mode on` (Qwen4 и др.). `-ot ...=CPU` не добавляется — ломает --fit (#27872) |
| OLLAMA_SWA_FULL | 1 (дефолт выкл) | pass `--swa-full` to llama-server: full-size sliding-window-attention KV cache. Обход llama.cpp#21831 (инцидент 2026-12-10): при reuse KV после резкой смены истории SWA-модели тихий full re-processing → minutes-long stalls / HTTP 500; полный window держит long vision runs стабильными ценой доп. RAM |
| OLLAMA_WHERE_IS_MY_LLAMA_CPP | /usr/local/lib/ollama (default) | активная сборка llama.cpp (llama-server + ggml *.so); см. §8 |
| LLAMA_ARG_BATCH / LLAMA_ARG_UBATCH | 1024 / 256 | лимиты батча prompt processing (дефолт 2048/512): короче ядра GPU → защита от watchdog-убийств длинных промптов, см. §9 |
| GGML_CUDA_DISABLE_GRAPHS | 1 (только в `/etc/ollama/env`) | выключить CUDA graphs: обход Xid 8 / `CUDA error: the launch timed out` на sm_120, см. память `2026-11-29-cuda-launch-timeout-root-cause.md`. В `~/.ollama/env` — закомментирована |
| OLLAMA_PROVIDERS_CONFIG

После правки `/etc/ollama/env`: `sudo systemctl daemon-reload && sudo systemctl restart ollama`
(TUI подхватит при следующем старте, self-restart). Для разового override без правки файла:
`LAMA_MODEL=xyz lama`, `OLLAMA_HOST=127.0.0.1:11435 ollama serve` и т.п.

**Грамматика bool-переменных fork'а** (`envconfig.BoolWithDefault`, коммит 3e3b7ddb1):
вкл = `1`/`t`/`true`, выкл = `0`/`f`/`false`/`off` (регистр и обрамляющие пробелы не важны).
`on`/`yes` НЕ распознаются и дают дефолт. Любая не распознанная строка → дефолт
(раньше — молча `true`/вкл; опечатка в env-файле больше не может включить фичу).
Действует на все bool-переменные: OLLAMA_FLASH_ATTENTION, OLLAMA_GO_TEMPLATE,
OLLAMA_VULKAN, OLLAMA_IGPU_ENABLE, OLLAMA_CORS и др.

**Не делать:** export OLLAMA_*/LAMA_* в `.zshrc`/`.bashrc` — это второй источник правды
(прецедент 10.11: LAMA_MODEL жила в zshrc, а drop-in'ов TUI не видел).

## 8. Переключение сборки llama.cpp (без пересборки Go)

**Готовые бинарники для быстрой замены:** можно не собирать llama.cpp из исходников,
а скачать готовый релиз с https://github.com/ggml-org/llama.cpp/releases и просто
указать путь к нему через переменную `OLLAMA_WHERE_IS_MY_LLAMA_CPP` в env-файле.
Пример активной переменной (`~/.ollama/env`):
```bash
# Active llama.cpp build directory (llama-server + ggml backends). Point this at
# a new build to switch engines quickly without rebuilding ollama.
# Default: /usr/local/lib/ollama
OLLAMA_WHERE_IS_MY_LLAMA_CPP=/home/voron/.ollama/llama-b13045
```

Это НЕ то же, что §3 (`voron-build.sh` собирает `ollama`/`lama`/`bee` из Go-кода).
Здесь меняется только каталог с готовыми `.so` + бинарником `llama-server`, на который
указывает переменная **`OLLAMA_WHERE_IS_MY_LLAMA_CPP`** (default: `/usr/local/lib/ollama`).
Код — `ml/path.go`: если var задан абсолютным путём, каталог становится первым
кандидатом в поиске; при unset — штатный автодетект без изменений.

### Как переключить
1. Новая сборка llama.cpp → любой каталог с абсолютным путём (flat-структура: `llama-server`,
   `libggml*.so`, `libllama.so` … в одном месте, как в штатном `/usr/local/lib/ollama`).
2. **Каталог должен быть читаем пользователем `ollama`** (демон работает под этим юзером,
   а не под `voron`). Для путей внутри `/home/voron/...` — минимум: `chmod o+x` на каждое
   звено цепочки пути (execute-право, без раскрытия чтения списков).
3. Записать значение в **`~/.ollama/env`** (высший приоритет; `/etc/ollama/env`
   тоже работает, но user file его переопределит). Юнит содержит
   `Environment="HOME=/home/voron"`, поэтому демон читает домашний файл `voron`.
   ⚠️  **Права:** демон стартует через systemd от `User=ollama`, поэтому каталог и
   сам env-файл должны быть ему доступны: для путей внутри `/home/voron/...` —
   минимум `chmod o+x` на каждое звено цепочки пути (execute-право, без раскрытия
   чтения списков) + файл env читаем (`o+r`).
4. `sudo systemctl restart ollama`
5. Проверка: `ps aux | grep llama-server` → бинарник должен стартовать из нового каталога
   (прогнать любой чат, чтобы модель загрузилась, если не загружена).

**LLAMA_CPP_VERSION (repo root) = ТОЛЬКО CMake-пин для source-build** (`cmake -B build .` →
FetchContent). Рантайм от него НЕ зависит, `voron-build.sh` его не читает.
При переключении сборок его трогать НЕ нужно; перед CMake-source-build
синхронизировать со значением активной переменной (b-номер виден в имени каталога).

### Чего НЕ нужно делать
- **LD_LIBRARY_PATH менять не надо** — бинарники `llama-server` имеют `RUNPATH=$ORIGIN`,
   сами находят соседние `.so` относительно своего расположения (проверено через
   `readelf -d`). Строка `Environment="LD_LIBRARY_PATH=/usr/local/lib/ollama:…"` в юните
   осталась исторической, для переключения сборок она не требуется.
- Пересобирать Go-бинарники (`voron-build.sh`) тоже не нужно — это отдельный механизм (§3).

### Откат
```bash
sudo sed -i '/^OLLAMA_WHERE_IS_MY_LLAMA_CPP=/d' /etc/ollama/env
chmod 750 /home/voron   # если делали o+x только для этого переключения
sudo systemctl restart ollama
```

## 9. Краткая история (чтобы не гадать)

- `0.40.12-voron-06112026` — база перед пересборками 07–08.11
- `0.40.12-voron-07112026` — добавлен бинарник `lama` (см. память `lama-binary-added-2026-11-07.md`)
- `0.40.12-voron-08112026` — `/add` принимает PDF (pdftotext), см. память `2026-11-08_add-pdf-pdftotext.md`. **Первый раз, когда lama собирали отдельно и упустили — с этого дня правило «всегда оба»**
- `0.40.12-voron-10112026` — единый файл конфигурации `/etc/ollama/env`: envconfig-fallback для TUI/lama, все drop-in'ы удалены (см. §6), web-инструменты агента отключаются из файла, а не из systemd. См. план `vb-ollama-long-memory/plans/2026-11-10-single-env-file.md`
- `e8925ac45` — добавлена глобальная переменная `OLLAMA_WHERE_IS_MY_LLAMA_CPP` (envconfig + ml/path.go)
- 22.11.2026 — починено переключение сборок на практике: var должен жить в `/etc/ollama/env`, а не только в `~/.ollama/env`, + права `o+x` по цепочке пути для юзера `ollama`. См. §8, память `vb-ollama-long-memory/2026-11-22_ollama_where_is_my_llama_cpp_fixed.md`
