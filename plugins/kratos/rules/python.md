# Kratos Code Review — Python Rules

> Extends `default.md`. These rules apply to any Python file (`.py`), including services, scripts, tests and migrations written in Python.
> Project-specific overrides live in `.claude/.Arena/review-rules/python.md`.

Based on common correctness and safety practices for Python 3 services. Framework notes (FastAPI, Django, SQLAlchemy) are called out where behavior diverges.

---

## Correctness (Tier 1)

These produce wrong results or silent data loss. Treat as `[BLOCKER]`.

### mutable-default-argument — `[BLOCKER]`

A function must not use a mutable object (`[]`, `{}`, `set()`, a dataclass instance) as a default argument. The object is created once and shared by every call.

```python
# BLOCKER — every call appends to the same list
def add_item(item, items=[]):
    items.append(item)
    return items

# Correct
def add_item(item, items=None):
    items = [] if items is None else items
    items.append(item)
    return items
```

### swallowed-exception — `[BLOCKER]`

A bare `except:` or `except Exception:` must not discard the error (`pass`, `continue`, a default return) without a log line or a re-raise. A bare `except:` also catches `KeyboardInterrupt` and `SystemExit`.

```python
# BLOCKER — a failed write looks like success
try:
    save(order)
except Exception:
    pass

# Correct — narrow type, and the failure is visible
try:
    save(order)
except IntegrityError:
    logger.exception("order %s not saved", order.id)
    raise
```

### blocking-call-in-async — `[BLOCKER]`

An `async def` function must not call blocking I/O (`requests.*`, `time.sleep`, a synchronous DB driver, `open()` on a large file) directly. It stops the event loop for every other request. Use the async client, or `await asyncio.to_thread(...)`.

### unawaited-coroutine — `[BLOCKER]`

A coroutine call must be awaited, gathered, or stored as a task that something keeps a reference to. `asyncio.create_task(...)` with no stored reference can be garbage-collected before it finishes.

### naive-datetime-in-comparison — `[WARNING]`

A timezone-naive `datetime` (`datetime.now()`, `datetime.utcnow()`) must not be compared with, subtracted from, or stored next to an aware one. Use `datetime.now(timezone.utc)`.

### float-for-money — `[WARNING]`

Money and quantities that must sum exactly use `Decimal` or integer minor units, never `float`.

---

## Safety (Tier 2)

### sql-built-from-strings — `[BLOCKER]`

A query must bind values as parameters. An f-string, `%` formatting or `+` that puts a value into SQL text is an injection path, also inside `text()` or `cursor.execute()`.

```python
# BLOCKER
cursor.execute(f"SELECT * FROM users WHERE name = '{name}'")

# Correct
cursor.execute("SELECT * FROM users WHERE name = %s", (name,))
```

### unsafe-deserialization — `[BLOCKER]`

`pickle.loads`, `yaml.load` without `SafeLoader`, `eval` and `exec` must not receive data that crosses a trust boundary (request body, queue message, uploaded file, cache shared with other services).

### shell-with-user-input — `[BLOCKER]`

`subprocess` calls must pass an argument list, not `shell=True` with interpolated input. `os.system` with interpolated input is the same defect.

### secret-in-source-or-log — `[BLOCKER]`

A credential, token or connection string must not appear as a literal in source, in a default argument, or in a log or exception message. Read it from configuration and log only a name or the last 4 characters.

### request-without-timeout — `[WARNING]`

An outbound HTTP call (`requests`, `httpx`, `aiohttp`, `urllib`) must set a timeout. The default for `requests` is to wait forever.

---

## Resilience (Tier 6)

### resource-without-context-manager — `[WARNING]`

A file, lock, connection, session or cursor is opened with `with` / `async with`, or closed in `finally`. An exception between open and close must not leak it.

### transaction-left-open-on-error — `[BLOCKER]`

A code path that writes to the database must commit or roll back on every exit, including the exception path. A session that stays open after an error holds its locks until the connection is recycled.

### retry-without-bound — `[WARNING]`

A retry loop has a maximum attempt count and a delay that grows. A loop that retries a non-idempotent write (a payment, an order submit) needs an idempotency key, or it must not retry.

---

## Performance (Tier 7)

### query-in-loop — `[WARNING]`

A loop must not run one query or one HTTP call per item when one batched call returns the same data (`WHERE id IN (...)`, `selectinload`, `prefetch_related`, a bulk endpoint).

### unbounded-read — `[WARNING]`

A query or file read whose size grows with production data has a limit, a page, or a stream. `.all()` on a table that grows, or `f.read()` on an upload, is flagged.

---

## Maintainability (Tier 8)

### missing-type-hints-on-public-api — `[SUGGESTION]`

A public function, method or dataclass field that other modules import carries type hints, when the surrounding module already uses them.

### test-that-cannot-fail — `[WARNING]`

A test asserts on the behaviour under test. A test with no assertion, an assertion only on a mock the test itself configured, or a `try/except` around the assertion is flagged.

### test-writes-outside-sandbox — `[BLOCKER]`

A test must not write to real configuration, a real `.env` file, a shared database or a path outside `tmp_path`. Patch the path or use a fixture.

---

## What Does NOT Count as a Violation

Do not flag:
- Formatting and import order (the project's formatter and linter own those)
- `print` in a script that is run by hand and not imported
- A broad `except Exception` at a process boundary (a worker loop, a request handler) that logs with the traceback and continues
- Missing type hints in a module that has none
- Sync I/O in a sync function, or in a script
- A choice between dataclass, Pydantic model and `TypedDict` (project preference)
