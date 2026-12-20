# ui

A small web page for the intent API. People can create intents, watch them become ready, and edit, retry or delete them, without writing `curl` commands.

The page has **no rules of its own**. Every action is a call to `/v1`, and every check is the API's. If the API refuses something, the page shows the API's message.

## How it is served

The files in `static/` are plain HTML, CSS and JavaScript. There is no build step.

- `ui.go` embeds `static/` into the `trellis-api` program (`go:embed`). No extra program or file is needed.
- `Handler()` serves it under `/ui/`. It sends `Cache-Control: no-cache`, so a new release is never hidden by an old copy.
- `trellis-api` also redirects `/` to `/ui/`.
- Because the page and the API share one address, there is no CORS setup.

With `make run`, open http://localhost:8080/.

## What the page shows

The sidebar lists the intent types. Each one shows how many requests are in progress and how many need attention. The team box filters everything, and is remembered in the browser.

| Page | What you can do |
|---|---|
| Board, for one intent type or all | See the requests that **need attention**, the ones **in progress** and the **recent** ones that are ready, last changed first. Retry a blocked request, or go and edit a failed one, right there. |
| One request, beside the board | See its steps, errors, outputs and settings. Retry, edit, duplicate or delete it. |
| New request / Edit / Duplicate | Fill in a form. Duplicate starts a new request from an old one's settings. |

Everything on screen refreshes every 2 seconds while the tab is visible, and only redraws when something changed. Delete takes two clicks, so it can't happen by accident.

A request on the page is an intent. The page reads where it is from its `status`, `message`, `errors` and `revision`:

| Section | Intents that are |
|---|---|
| Needs attention | `blocked`, `failed`, or `deleting` with an error that isn't `transient` |
| In progress | `pending`, `provisioning`, `updating`, or `deleting` normally |
| Recent | `ready` |

## How the form is built

The form is not hard-coded. The page asks the API for the chosen version's contract (`GET /v1/intent-definitions/{name}/versions/{version}`) and builds fields from its JSON Schema.

- Nested settings get real fields: an object is a group, and a map or a list has **Add** and **Remove**. A setting with no shape to build from is the only one typed as JSON.
- Required vars come first, then the optional ones. Optional vars left empty are not sent, so defaults apply.
- Secret vars are password inputs. They are never shown back, so editing asks for them again.
- Immutable vars are locked when editing, and sent back exactly as stored.
- An error from the API shows on the field its path names, such as `vars.buckets.invoices.retention_days`.
- Numbers are sent exactly as typed, and never pass through a JavaScript float. The API stores numbers in one exact form, and the page must not change them first.

Editing sends the intent's `ETag` as `If-Match`. If someone else changed it first, the API answers `412` and the page tells you to look at the latest state.

## Files

| File | What |
|---|---|
| `ui.go` | Embeds the files and serves them. |
| `static/index.html` | The page frame. |
| `static/app.js` | The sidebar, the routes and the refresh. |
| `static/requests.js` | The board, and one request beside it. |
| `static/form.js` | New, edit and duplicate. |
| `static/lib.js` | Shared: exact numbers, API calls, showing values. |
| `static/app.css` | The look. |

Text that comes from the API is always inserted as text, never as HTML.
