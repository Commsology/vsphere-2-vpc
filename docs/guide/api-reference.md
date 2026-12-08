# Look up the v2vd HTTP API for moves to IBM Cloud VPC

The v2vd server answers HTTP calls under `/api/v1`. This page lists every call, its login, its request and answer, and how a move runs and is followed.

The web interface and the `v2v` command both use these calls. A script can use them too. The web interface's **API reference** link opens an interactive page at `/api/docs`, which lists every call with its request and answer and lets a signed-in user try a call. The page and its scripts are built into `v2vd` (Swagger UI, Apache License 2.0), so it works with no internet. The machine-readable description is `openapi.yaml`, an OpenAPI 3.1 file that `v2vd` serves at `/api/v1/openapi.yaml` and that is in the repository at `internal/api/openapi.yaml`. It holds every field of every request and answer. Two Go tests keep both files in step with the code: one fails when a route in the route table is missing from `openapi.yaml`, and one fails when a route is missing from the tables on this page.

## Terms used in this page

- **v2vd:** the server program that plans and runs moves. It runs on the control server in your VPC.
- **IAM access token:** a short-lived token that IBM Cloud Identity and Access Management (IAM) gives to a user. `v2vd` accepts it in an `Authorization: Bearer` header.
- **Access group:** the IBM Cloud IAM access group that `v2vd` allows. A caller who is not in it is refused.
- **Session:** a browser sign-in that lasts 8 hours. The web interface uses it in place of a token.
- **CSRF token:** a value that a session returns and that a browser call which changes something must send back in `X-CSRF-Token`. It stops a page of another site from using the session.
- **Plan:** the settings of one move: the source machine, the target server, the worker and the disks.
- **Move:** one run of a plan. It has a record that `v2vd` keeps for the whole run.
- **Server-sent events:** a response that stays open while the server sends text events, as the `text/event-stream` content type defines.

## Reach the API and sign in

`v2vd` listens on the address in `V2V_LISTEN` (default `:8443`) over HTTPS with its own certificate. Every address on this page is relative to `https://<control server>:8443/api/v1`.

Every call needs a login except the calls marked "No login" in the tables. There are two ways to log in.

- **Bearer token.** Send `Authorization: Bearer <IAM access token>`. The token must belong to a member of `v2vd`'s access group. A call with a token needs no CSRF token.
- **Browser session.** `POST /session` with `{"apiKey": "<your own IBM Cloud API key>"}`. `v2vd` exchanges the key once with IAM, forgets it, and sets the `v2v_session` cookie: HTTP-only, `Secure`, `SameSite=Strict`, valid for 8 hours, sent only to paths under `/api/v1`. The answer holds the session's CSRF token. A call that is not `GET`, `HEAD` or `OPTIONS` and has only the cookie must send that token in `X-CSRF-Token`, or it fails with 403 and the code `csrf-token-missing`. A call with no `Authorization` header and a cookie that has ended fails with 401. More than 10 sign-in attempts from one address in a minute fail with 429 and the code `signin-rate-limited`; the `Retry-After` header holds 60.

A call with an `Authorization` header never uses the cookie.

`ibmcloud iam oauth-tokens` prints an IAM access token. Put the whole `Bearer ...` value in a variable, set the address of the API, then call it:

```sh
export IBM_TOKEN="Bearer ACCESS_TOKEN"
export V2V_API="https://V2VD_ADDRESS:8443/api/v1"
curl --silent --cacert V2VD_CERT.pem --header "Authorization: $IBM_TOKEN" "$V2V_API/moves"
```

## Try the calls from the interactive page

Open `https://<control server>:8443/api/docs`, or choose **API reference** at the foot of the side navigation of the web interface; the link opens the page in a new tab. The page itself needs no login. Sign in to the web interface first: the page reads the description from `/api/v1/openapi.yaml`, which needs a login, and sends each call with your session cookie. If you are not signed in, the page says so and links to the web interface.

![The interactive API reference with the GET /healthz call opened. Try it out is on and the server answered 200.](images/api-reference-01-try-it.png)

![The side navigation of the web interface. API reference is the last entry, below Settings.](images/api-reference-01-side-link.png)

![The interactive API reference opened from that link, with the title of the description and the list of calls.](images/api-reference-02-opened.png)

Choose a call, choose **Try it out**, fill the fields and choose **Execute**. The page follows the same rules as any other client:

- A call that changes something sends the session's CSRF token in `X-CSRF-Token`; the page reads it from `GET /session` when it opens. A call with no token fails with 403, as it does anywhere.

  The next picture shows `POST /plans/check`, which checks a plan and saves nothing. The box for `X-CSRF-Token` was left empty, and the curl line that the page shows for the call carries the header with the session's token. The server answered 200 with the plan's warnings. The token and the plan body are covered in the picture.

  ![The POST /plans/check call after Execute. The curl line shows the X-CSRF-Token header, and the server response is 200 with the plan's first warning.](images/api-reference-03-try-it-changing-call.png)

- A call is made with your own login, so it can do only what your session may do. **Try it out** on a call that starts or cancels a move really does it.
- **Authorize** lets you paste an IAM access token for the calls. The page cannot load the description with a token alone: sign in to the web interface to open it.
- `GET /moves/{id}/events` stays open and sends events, which the page is not built to follow; use `curl` as shown below.

## Errors

Every error has the same JSON body, with the HTTP status of the call:

```json
{"error":"there is no move with id nope","next":"v2v move status needs a move id: GET /api/v1/moves lists every move, and the folders under the data directory's moves folder are named by id","code":"move-not-found","help":"/docs/reference/errors/#move-not-found"}
```

- `error` says what is wrong in plain words.
- `next` suggests what to do.
- `code` is the stable code of the message. `GET /help/{code}` returns its entry with no login.
- `help` is the path of the entry in the errors reference.
- `refusals`, only on a refused plan, lists every reason with its `code`, `message` and `help`.

A refused plan answers 422. The body's `code` is the first reason's code. A body that is not valid JSON of the shape the call takes, or that holds a field the call does not know, answers 400 with the code `request-body-invalid`; the API refuses unknown fields so that a typo is not ignored. A path that no route serves answers 404 with `no-such-call`. A path that exists with another method answers 405 with `method-not-allowed` and an `Allow` header. No answer holds a credential: every JSON answer, log line and event passes the same secret filter as the move logs.

Common statuses: 400 the request is wrong, 401 no valid login, 403 not in the access group or no CSRF token, 404 not found, 409 the state of the move or the source does not allow the call, 422 the plan is refused, 429 too many moves running or too many sign-ins, 502 a source or IBM Cloud did not answer.

## How the call tables read

Each table lists the calls of one group. A call that changes something needs `X-CSRF-Token` when it is authorised by a session cookie. The Errors column lists the statuses `openapi.yaml` gives besides 401, which every call except those marked "No login" can also answer. Fields of a body are in `openapi.yaml` under the schema named in the Request column.

## Calls: service and sign-in

| Call | What it does | Request | Answer | Errors |
|---|---|---|---|---|
| `GET /healthz` | No login. Says that `v2vd` runs and its version. | none | 200 `{"status","version"}` | none |
| `POST /session` | No login. Signs in with an API key. | body `apiKey` | 200 `Session`: `user`, `email`, `csrf`, `expires` | 400, 401, 403, 429, 503 |
| `GET /session` | Says who is signed in and returns the CSRF token of a cookie session. | none | 200 `Session` | none |
| `DELETE /session` | Signs out and clears the cookie. | none | 204 | 403 |
| `GET /openapi.yaml` | Returns `openapi.yaml`. | none | 200 `application/yaml` | none |
| `GET /help` | No login. Lists the help table. | none | 200 list of `HelpEntry` | none |
| `GET /help/{code}` | No login. Returns one entry. | path `code` | 200 `HelpEntry` | 404 |
| `GET /settings` | Shows the settings that the page may show. | none | 200 `Settings` | none |
| `GET /sources` | Lists the sources and the last check of each. | none | 200 list | none |
| `GET /hooks` | Lists the installed hooks. | none | 200 list of names | 409 |

*Table 1. The service and sign-in calls.*

## Calls: plans and mappings

| Call | What it does | Request | Answer | Errors |
|---|---|---|---|---|
| `POST /plans` | Proposes, checks and saves a plan. | body `ProposeRequest` | 201 `SavedPlan`, `Location` header | 400, 404, 422, 500, 502 |
| `POST /plans/check` | Checks a plan. Saves nothing. | body `Plan` | 200 `{"warnings"}` | 400, 422, 500 |
| `GET /plans` | Lists saved plans, newest first. | none | 200 list of `SavedPlan` | none |
| `GET /plans/{id}` | Returns one saved plan. | path `id` | 200 `SavedPlan` | 404 |
| `GET /mappings` | Lists saved mappings. | none | 200 list of `Mapping` | 500 |
| `GET /mappings/{name}` | Returns one mapping. | path `name` | 200 `Mapping` | 404, 422, 500 |
| `PUT /mappings/{name}` | Saves a mapping. | path `name`, body `Mapping` | 200 `Mapping` | 400, 422, 500 |
| `DELETE /mappings/{name}` | Deletes a mapping. | path `name` | 200 `{"deleted"}` | 404, 500 |

*Table 2. The plan and mapping calls.*

## Calls: moves

| Call | What it does | Request | Answer | Errors |
|---|---|---|---|---|
| `POST /moves` | Starts a move in the background. | body `StartRequest` | 202 `Record`, `Location` header | 400, 404, 409, 422, 429, 500 |
| `GET /moves` | Lists moves, newest first. | query `source` | 200 list of `Record` | none |
| `GET /moves/export` | Downloads move records as a `.tar.gz` archive. | query `id` (repeatable), `source` | 200 `application/gzip` | 404, 500 |
| `GET /moves/{id}` | Returns a move with its predicted and measured stop. | path `id` | 200 `MoveView` | 404 |
| `POST /moves/{id}/switchover` | Asks a warm move to stop the source and finish. | path `id` | 202 `Record` | 404, 409 |
| `POST /moves/{id}/cancel` | Cancels a running move. | path `id` | 202 `Record` | 404, 409, 500 |
| `POST /moves/{id}/resume` | Continues a running move that no live process holds. | path `id` | 202 `Record` | 404, 409, 422, 500 |
| `POST /moves/{id}/release` | Deletes what a move kept for diagnosis. | path `id` | 200 `Record` | 404, 409, 500 |
| `POST /moves/{id}/keep` | Keeps a failed bare metal server for up to 24 more hours. | path `id`, body `hours` (1 to 24) | 200 `Record` | 400, 404, 422, 500 |
| `POST /moves/{id}/publish-withdrawn` | Records that a lost Veeam publish was withdrawn by hand. | path `id` | 200 `Record` | 404, 409, 500 |
| `GET /moves/{id}/log` | Returns the move log. | path `id` | 200 `text/plain` | 404 |
| `GET /moves/{id}/events` | Follows a move live. | path `id` | 200 `text/event-stream` | 404 |
| `GET /moves/{id}/agent` | Downloads the per-move warm-move agent file. | path `id` | 200 `application/octet-stream` | 404 |
| `GET /moves/{id}/console` | Reads the serial console of the new server or the worker. | path `id`, query `server`, `copy` | 200 `text/plain` | 400, 404, 409, 410, 502 |
| `POST /moves/{id}/console/wake` | Sends a return to the console and reads it. | path `id`, query `server` | 200 `text/plain` | 400, 404, 409, 410, 502 |

*Table 3. The move calls.*

## Calls: batches

| Call | What it does | Request | Answer | Errors |
|---|---|---|---|---|
| `POST /batches/check` | Checks a batch as a whole. Saves nothing. | body `BatchRequest` | 200 `BatchCheck` | 400, 422, 500 |
| `POST /batches` | Checks and starts a batch, in waves. | body `BatchRequest` | 202 `{"id"}` | 400, 422, 500 |
| `GET /batches` | Lists batches, newest first. | none | 200 list of `BatchView` | 500 |
| `GET /batches/{id}` | Returns one batch. | path `id` | 200 `BatchView` | 404 |
| `POST /batches/{id}/switchover` | Asks the warm moves to switch over, wave by wave. | path `id` | 202 `BatchView` | 404, 409 |
| `POST /batches/{id}/cancel` | Cancels a batch. | path `id` | 202 `BatchView` | 404, 500 |

*Table 4. The batch calls.*

## Calls: source and VPC lists

These calls read the source or IBM Cloud with the settings in `v2vd`'s environment and return what they report. They judge nothing; a plan does that. A call that needs a source `v2vd` does not have answers 409 with the code `source-not-configured`. A source or IBM Cloud that does not answer gives 502.

| Call | What it does | Request | Answer | Errors |
|---|---|---|---|---|
| `GET /vsphere/vms` | Lists vCenter VMs. | query `folder`, `source` | 200 list | 409, 502 |
| `GET /hyperv/vms` | Lists Hyper-V VMs. | query `source` | 200 list | 409, 502 |
| `GET /ocpv/vms` | Lists the VMs of one OpenShift namespace. | query `namespace` (required), `source` | 200 list | 400, 404, 409, 502 |
| `GET /vbr/vms` | Lists machines with Veeam restore points. | query `source` | 200 list | 409, 502 |
| `GET /vbr/vms/{name}/restore-points` | Lists the restore points of one machine. | path `name`, query `source` | 200 list | 404, 409, 502 |
| `GET /classic/virtual-servers` | Finds one Classic virtual server. | query `ref` (required), `source` | 200 `ClassicServer` | 400, 404, 409, 502 |
| `GET /classic/bare-metal-servers` | Finds one Classic bare metal server. | query `ref` (required), `source` | 200 `ClassicServer` | 400, 404, 409, 502 |
| `GET /vpc/zones` | Lists zones. | query `region` (required) | 200 list | 400, 502 |
| `GET /vpc/subnets` | Lists subnets. | query `region` (required), `vpc` | 200 list | 400, 502 |
| `GET /vpc/security-groups` | Lists security groups of a VPC. | query `region`, `vpc` (both required) | 200 list | 400, 502 |
| `GET /vpc/profiles` | Lists server profiles. | query `region` (required) | 200 list | 400, 502 |
| `GET /vpc/bare-metal-profiles` | Lists bare metal profiles with drives and price. | query `region` (required), `zone` | 200 list | 400, 502, 503 |
| `GET /vpc/keys` | Lists SSH keys. | query `region` (required) | 200 list | 400, 502 |
| `GET /vpc/images` | Lists images. | query `region` (required) | 200 list | 400, 502 |

*Table 5. The source and VPC list calls.*

## How a move runs

`POST /moves` returns 202 as soon as the move has started, with the move's `Record` and its path in the `Location` header. The move then runs inside `v2vd`, not inside the call. It carries on if the caller disconnects or its session ends. The call checks the plan again before it starts, so a plan that would now be refused answers 422 and starts nothing.

A start request holds `mode` (`cold` or `warm`, and it must equal the plan's `mode`), and `plan`, `planId` or both. With both, the plan is the edited copy of the saved plan.

A start can fail with these statuses. 409: another running move has the same server name, fixed address or source VM. 429: the limit of moves at one time is reached. 422: the plan is refused, or `mode` is not `cold` or `warm`, or neither `plan` nor `planId` is sent. 404: the saved plan is not there.

To follow the move, use either of these:

- Poll `GET /moves/{id}`. `record.outcome.status` is `running` until the move ends, then `succeeded` or `failed`. `runHere` is `true` when `v2vd` runs the move now. `predicted` is how long a switchover would stop the VM, and `measured` is how long it did, both in nanoseconds.
- Open `GET /moves/{id}/events`.

A warm move copies while the machine runs, then waits. `POST /moves/{id}/switchover` asks it to stop the source and finish. A running move is cancelled with `POST /moves/{id}/cancel`, which `v2vd` finishes even if the caller goes away.

## Log and event streams

`GET /moves/{id}/log` returns the whole log so far as `text/plain`, with secrets removed. It is empty until the move writes its first line.

`GET /moves/{id}/events` returns `text/event-stream`. The stream has no write deadline. It sends:

1. `event: record`, with the current record as JSON.
2. For a move that is still running, `event: log` for each log line so far, then for each new line. The data is a JSON string.
3. `event: record` each time the record changes.
4. `event: end`, with the final record, when the move ends. The stream then closes.

A stream opened on a move that has ended sends `record` and `end` and closes. A stream that a session cookie authorised closes when the session ends; `v2vd` checks every 30 seconds. A stream that a bearer token authorised has no session to end. Read it with `curl --no-buffer`.

## Examples

The examples call a test server that runs `v2vd`'s own handlers. Long bodies are shortened with `...`. Ids, times and the other values are those of that server.

### Propose a plan

```sh
curl --silent --header "Authorization: $IBM_TOKEN" --header "Content-Type: application/json" \
  --data '{"vm":"app01","subnet":"sn-1","ip":"10.1.0.20"}' "$V2V_API/plans"
```

The answer is 201 with the header `Location: /api/v1/plans/571ac735`:

```json
{"id":"571ac735","created":"2026-12-07T14:02:16.513117Z","createdBy":"neil@example.com (IBMid-1)","plan":{"version":1,"vm":{"vcenter":"https://vc.example/sdk","moref":"vm-9","name":"App 01"},"guest":{"family":"linux","os":"Ubuntu Linux (64-bit)","osSystem":"ubuntu","osVersion":"24.04","firmware":"efi"},"target":{"region":"eu-de","zone":"eu-de-3","resourceGroup":"vsphere-2-vpc-rg","vpc":"v2v-vpc","subnet":"v2v-sn","ip":"10.1.0.20","name":"app-01","profile":"bx3d-4x20", ...},"worker":{"profile":"bx2-4x16","image":"ibm-ubuntu-24-04-3-minimal-amd64-2","bootGB":50},"disks":[{"key":2000,"name":"Hard disk 1","sizeBytes":322122547200,"role":"boot","capacityGB":300,"volumeProfile":"sdp", ...}, ...],"mode":"cold"},"warnings":[{"code":"plan-mac-changes","message":"the new server's card gets a MAC address VPC chooses ...","help":"/docs/reference/errors/#plan-mac-changes"}]}
```

A fixed address outside the subnet is refused with 422:

```json
{"error":"the plan would be refused: the fixed address 192.168.9.9 is outside subnet v2v-sn, whose range is 10.1.0.0/24; choose an address inside it","next":"fix every reason listed and try again: POST /api/v1/plans/check shows what is wrong with a plan without starting a move, and POST /api/v1/plans proposes a new one","code":"ip-outside-subnet","help":"/docs/reference/errors/#ip-outside-subnet","refusals":[{"code":"ip-outside-subnet","message":"the fixed address 192.168.9.9 is outside subnet v2v-sn, whose range is 10.1.0.0/24; choose an address inside it","help":"/docs/reference/errors/#ip-outside-subnet"}]}
```

### Start a move

```sh
curl --silent --header "Authorization: $IBM_TOKEN" --header "Content-Type: application/json" \
  --data '{"mode":"cold","planId":"571ac735"}' "$V2V_API/moves"
```

The answer is 202 with the header `Location: /api/v1/moves/m1`:

```json
{"id":"m1","startedBy":"neil@example.com (IBMid-1)","started":"2026-12-07T14:02:16.515444Z","ended":"0001-01-01T00:00:00Z","plan":{ ... },"steps":null,"ledger":{"entries":null},"outcome":{"status":"running"}}
```

### Read the status

```sh
curl --silent --header "Authorization: $IBM_TOKEN" "$V2V_API/moves/m1"
```

The answer is 200:

```json
{"record":{"id":"m1","startedBy":"neil@example.com (IBMid-1)", ... ,"outcome":{"status":"running"}},"runHere":true,"predicted":{"total":0,"shutdown":0,"finalPass":0,"convert":0,"create":0,"known":false}}
```

A move id that does not exist answers 404 with the body shown under Errors.

### Read the log

```sh
curl --silent --header "Authorization: $IBM_TOKEN" "$V2V_API/moves/m1/log"
```

```text
plan accepted
copying disk 1 of 2
```

### Follow the events of a finished move

```sh
curl --silent --no-buffer --header "Authorization: $IBM_TOKEN" "$V2V_API/moves/m1/events"
```

```text
event: record
data: {"id":"m1", ... ,"outcome":{"status":"succeeded"}}

event: end
data: {"id":"m1", ... ,"outcome":{"status":"succeeded"}}
```

### Calls with no login or a wrong login

A call with no `Authorization` header and no cookie answers 401:

```json
{"error":"the call has no Authorization header","next":"sign in","code":"auth-header-missing","help":"/docs/reference/errors/#auth-header-missing"}
```

A caller outside the access group answers 403:

```json
{"error":"you are not in the IBM Cloud access group ag-1, which is the only group allowed to use v2vd","next":"ask for access","code":"not-in-access-group","help":"/docs/reference/errors/#not-in-access-group"}
```

## Open the reference from the web interface

The web interface has an **API reference** link at the foot of its side navigation. It opens `/api/v1/openapi.yaml` on the same `v2vd` in a new tab. `v2vd` serves that file from its own program, so the link works on a control server with no internet access, and the browser sends the session cookie, so the file opens for the signed-in user. A browser may show the YAML or save it, depending on how it treats the `application/yaml` content type.

## Next steps

- To plan and watch a move in the web interface, read [Plan and watch a VM move in the v2vd web interface](web-interface.md).
- To look up the settings that `v2vd` reads, read [Look up the environment settings of v2vd and the v2v command](settings.md).
- To find out why a move failed, read [Find out why a move failed in v2v and what to do next](failed-move.md).
