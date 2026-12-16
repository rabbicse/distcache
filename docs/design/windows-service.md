# Design note: distcache-server as a Windows service

Status: design only, nothing implemented. Windows binaries are a preview
(see [guide 3](../guides/03-deployment.md#5-windows-preview)).

## Goal

`distcache-server.exe` runs under the Service Control Manager (SCM): it
starts at boot without a logged-on user, shuts down cleanly (persisting
its data) when the service is stopped or Windows shuts down, and reports
its state to `services.msc` and `sc.exe query`. The root module stays
stdlib-only, so `golang.org/x/sys/windows/svc` is not an option: the
service control protocol is implemented with `syscall` directly.

## Today

Without service support the server is a console program. Go's `os/signal`
already turns Ctrl-C into `os.Interrupt` and the console close, logoff and
shutdown events into `syscall.SIGTERM`, which `main` handles by saving and
exiting. Two gaps:

- Task Scheduler's "End" (and a task's time limit) kills the process
  without a console event: no signal, no save. With
  `appendonly yes` and `appendfsync everysec` at most about a second of
  writes is lost; without the AOF, everything since the last snapshot.
- Nothing tells the SCM the server is up, so it cannot be a real service.

## The protocol, in stdlib Go

All calls go through `syscall.NewLazyDLL("advapi32.dll")`:

| Win32 function | Use |
|---|---|
| `StartServiceCtrlDispatcherW` | Called from `main` on a goroutine locked to its OS thread (`runtime.LockOSThread`). It blocks for the life of the service and calls `ServiceMain` on a new thread. It fails with `ERROR_FAILED_SERVICE_CONTROLLER_CONNECT` (1063) when the process was not started by the SCM: that is how the binary tells "service" from "console" without a flag. |
| `RegisterServiceCtrlHandlerExW` | Inside `ServiceMain`: registers the control handler and returns the status handle. |
| `SetServiceStatus` | Reports `SERVICE_START_PENDING` (with `dwCheckPoint`/`dwWaitHint` while loading the snapshot or AOF), `SERVICE_RUNNING` once `srv.Ready()` closes, `SERVICE_STOP_PENDING` with increasing checkpoints while saving, and `SERVICE_STOPPED` with an exit code. |

`ServiceMain` and the handler are Go functions turned into C callbacks with
`syscall.NewCallback` (two callbacks for the whole process, far under the
runtime's limit). The table entry for the dispatcher is a two-element
`SERVICE_TABLE_ENTRYW` array (name, function pointer; then a null entry),
built from `syscall.UTF16PtrFromString`. The structs are a few `uint32`
fields and need no cgo.

Controls the handler accepts (`dwControlsAccepted`):

- `SERVICE_CONTROL_STOP` and `SERVICE_CONTROL_PRESHUTDOWN`: run the same
  path as SIGTERM today (close the console, `srv.Shutdown(save)`). The
  handler only signals a channel and returns at once, as the SCM requires;
  the stop runs on a normal goroutine that keeps reporting
  `STOP_PENDING` checkpoints every couple of seconds until it is done.
  `PRESHUTDOWN` (with `SERVICE_CONFIG_PRESHUTDOWN_INFO` set at install,
  for example 120 s, matching the systemd unit's `TimeoutStopSec`) gives a
  large data set time to save during a Windows shutdown; plain
  `SERVICE_CONTROL_SHUTDOWN` allows only a few seconds.
- `SERVICE_CONTROL_INTERROGATE`: report the current status again.

## Code layout

- `src/internal/winsvc` (build tag `windows`): the dispatcher, the two
  callbacks and a small `Run(name string, start func() error, stop func())`
  API. A `_other.go` file returns "not a service" so callers need no build
  tags.
- `src/cmd/distcache-server/main.go`: the body that today follows
  `server.New` moves into a function both paths call; on Windows, `main`
  first tries `winsvc.Run` and falls back to the console path on error 1063.
- Logging: a service has no console. Default `logfile` to
  `<dir>\distcache.log` when running as a service, and write the startup
  failure that stops the service to the Application event log through
  `ReportEventW` (advapi32 again) so it shows in Event Viewer.

## Installing

No install code in the binary at first: document `sc.exe`, which is on
every Windows machine.

```powershell
sc.exe create distcache binPath= "\"C:\Program Files\distcache\distcache-server.exe\" \"C:\ProgramData\distcache\distcache.conf\"" start= auto obj= "NT SERVICE\distcache"
sc.exe failure distcache reset= 86400 actions= restart/2000
sc.exe start distcache
```

`NT SERVICE\distcache` is a virtual account: no password to manage, its own
SID for file ACLs. `C:\ProgramData\distcache` (config, data, password file)
gets an ACL for that SID and Administrators only. A later
`distcache-server service install|uninstall` could wrap `CreateServiceW` and
`ChangeServiceConfig2W` the same way.

## Secrets

`requirepass-file` works unchanged, but `src/internal/secretfile` checks
only that the file is regular on Windows (`owner_other.go`): there are no
Unix mode bits. The service install docs must set the file's ACL
(`icacls file /inheritance:r /grant:r "NT SERVICE\distcache:R" Administrators:F`).
A follow-up could read the DACL with `GetNamedSecurityInfoW` and refuse a
file readable by Everyone or Users, which is the closest match to the Unix
rule.

## Testing

- Unit: the status/checkpoint state machine, with the advapi32 calls behind
  an interface.
- Integration (Windows CI): `sc.exe create` a test service pointing at a
  built binary with a temp `--dir`, start it, `PING` it with
  `distcache-cli`, write keys, `sc.exe stop`, check the snapshot was
  written and `sc.exe query` reports `STOPPED`; then `sc.exe delete`.
- Manual: shut Windows down with the service running and a data set large
  enough to need more than 5 s to save; the snapshot must be complete.

## Meanwhile

[Guide 3](../guides/03-deployment.md#5-windows-preview) points Windows
server users at Docker (the Linux image under Docker Desktop or WSL 2) or
at Task Scheduler with `appendonly yes`.
