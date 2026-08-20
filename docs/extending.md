# Расширение функционала crev

## Добавление анализатора через конфигурацию

Новые анализаторы подключаются исключительно через YAML. Изменений в Go-коде не требуется, если формат вывода инструмента уже поддерживается в `internal/analyzers/adapters.Registry()`.

```yaml
analyzers:
  - name: ruff
    command: ruff
    args: ["check", "--output-format=json", "{{.Files}}"]
    languages: ["python"]
    format: ruff-json
    timeout: 60s
    optional: true
```

Правила настройки:

- Поле `name` должно быть уникальным. Исполняемый файл из `command` должен присутствовать в `PATH` внутри контейнера/задания CI.
- Шаблон `{{.Files}}` разворачивается в список аргументов — по одному на каждый изменённый файл.
- Список `languages` фильтрует запуск анализатора по языкам диффа. Пустой список `languages` у анализатора означает запуск без ограничений по языкам. Если список языков пуст **в самом прогоне** (пустой дифф или неизвестные расширения файлов), все анализаторы пропускаются.
- Параметр `optional: true` (как в эталонном YAML): отсутствие исполняемого файла приводит к пропуску. Значение `optional: false` при отсутствии файла переводит прогон в состояние деградации.
- Значение `format` должно быть ключом из реестра адаптеров:

  `clang-tidy-text`, `clang-format-diff`, `cppcheck-xml`, `clippy-json`, `rustfmt-diff`, `govet-text`, `staticcheck-json`, `golangci-lint-json`, `ruff-json`, `mypy-json`, `sarif`, `format-diff`.

Инструменты, умеющие выводить результаты в формате SARIF, можно подключать с `format: sarif` без создания новых адаптеров. Если текстовый формат инструмента отсутствует в реестре, потребуется написать парсер на Go в `internal/analyzers/adapters/` и зарегистрировать его — это изменение исходного кода, а не только конфигурации.

Базовый образ содержит clang-tidy, clang-format, cppcheck, ruff, mypy и semgrep. Для использования clippy, rustfmt, go vet, staticcheck и golangci-lint необходима сборка языкового образа с аргументами `WITH_GO_ANALYZERS`, `WITH_RUST_ANALYZERS`. Статус SKIP при проверке этих анализаторов в `doctor` является ожидаемым для стандартного образа.

## Добавление пакета правил (Rule Pack)

Пакеты правил являются **встроенными в бинарный файл** (`internal/rules/packs/<id>/`). Секция `review.packs` в конфигурации может лишь переопределять параметры пакетов, присутствующих в `config.KnownPackIdentifiers()`. Неизвестные ключи приводят к ошибке валидации; добавить новый пакет только через YAML нельзя.

Шаги по добавлению нового пакета правил:

1. Создайте файлы `internal/rules/packs/<id>/pack.json` и `system.tmpl`.
2. Добавьте `<id>` в функцию `KnownPackIdentifiers()` в файле `internal/config/config.go`.
3. Убедитесь, что значение `id` внутри `pack.json` в точности совпадает с именем каталога.
4. Задайте `risk_class`, соответствующий одному из восьми классов риска (или `architecture`). Пакеты под конкретные языки именуются с суффиксом, например `concurrency.go`.
5. Запустите тесты: `go test ./internal/rules/ ./internal/config/` — тесты проверяют синхронность реестра и списка идентификаторов.

Пример переопределения в YAML:

```yaml
review:
  packs:
    performance:
      enabled: false
    security:
      severity_cap: critical
      min_confidence: 0.75
```

Порядок выбора пакета: сначала ищется специализированный `class.language`, если он существует и включён, иначе используется общий `class`. Отключение `concurrency.go` не отключает общий пакет `concurrency`.

## Добавление провайдера контекста

Функция `app.Review` всегда инициализирует встроенный провайдер на базе Tree-sitter. Дополнительные провайдеры из `context.providers` с типом `type: mcp` и флагом `enabled: true` объединяются с ним через провайдер `Multi`.

Провайдеры MCP являются опциональными, а их данные рассматриваются как недоверенные по свежести. Если сервер недоступен, медленно отвечает, не входит в белый список или возвращает ошибку, операция Fetch деградирует до пустого пакета с добавлением заметки и статусом `FreshnessUnknown` (с возвратом `nil` ошибки). Это не приводит к аварийному завершению ревью.

Список `tools` устроен по принципу «запрещено всё, что не разрешено явно». Записи в `mapping` обязаны указывать инструменты из этого списка. Поддерживаемые категории контекста: `definitions`, `callers`, `impact`, `tests`, `api_contract`.

## Подключение MCP-провайдера к CodeCortex

Проверено на кодовой базе CodeCortex в `/run/media/alex/artefacts/projects/open/codecortex` и с локальным исполняемым файлом `cortex` (`/home/alex/.local/bin/cortex`):

```text
Usage: cortex mcp start [OPTIONS]
```

Транспорт stdio используется по умолчанию (именно этот режим задействует MCP-клиент crev: `CommandTransport` поверх `command` + `args`). Это соответствует `crates/cortex-cli` (`cortex mcp start`) и файлу `configs/crev.yaml`.

```yaml
context:
  providers:
    - type: mcp
      name: codecortex
      command: cortex
      args: ["mcp", "start"]
      cwd: /absolute/path/to/the/repo/under/review
      env: {}
      tools:
        - get_patch_context
        - get_api_contract
        - get_impact_graph
        - get_test_context
      timeout: 60s
      startup_timeout: 15s
      call_timeout: 30s
      mapping:
        definitions: get_patch_context
        callers: get_impact_graph
        impact: get_impact_graph
        tests: get_test_context
        api_contract: get_api_contract
      enabled: true
```

В поле `cwd` следует передавать путь к репозиторию, проходящему ревью, чтобы CodeCortex использовал индекс этого проекта. Пустой `cwd` (как в эталонном YAML) использует рабочий каталог процесса crev — это корректно для `crev serve` только в том случае, если сервер был запущен внутри этого каталога.

Утилита `cortex` должна быть доступна в `PATH` окружения. Стандартный образ crev **не включает** CodeCortex. Оставляйте `enabled: false` (по умолчанию для CI), если бинарник отсутствует; в этом случае `doctor` даже не будет выводить проверку MCP (отключённые провайдеры пропускаются). Включайте провайдер только там, где установлен `cortex` и предварительно построен граф-индекс для репозитория.

Стандартный маппинг также зафиксирован в `internal/context.MCPToolMapping`. Метод `find_all_usages` присутствует в CodeCortex, но является заглушкой (stub) и не включён в разрешающий список.

Корректность вызова подтверждена командой `cortex mcp start --help` (протокол stdio по умолчанию). Сквозной вызов Fetch к живому индексу FalkorDB в рамках текущего этапа упаковки не выполнялся.
