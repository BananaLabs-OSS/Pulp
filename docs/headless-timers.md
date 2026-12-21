# Headless periodic controllers

A cell that must run periodic maintenance without a transport listener declares
`idle_ticks = true` at the top level of its `pulp.cell.toml`.

The host then delivers idle timer steps through the existing paced step loop.
Fiber applications register their periodic callback with `pulp.OnTick`.
This setting grants no HTTP, networking, storage, or effect authority. Those
capabilities remain separately declared and bound. Ordinary event-only cells
keep their default of no synthetic idle steps.

The flag participates in the application composition identity when enabled.
Absent/false preserves existing identity serialization. Release the runtime
support and opting-in manifest together; older runtimes do not honor this flag.
