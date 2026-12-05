# APC domain

APC describes and manages a project pod and its configured workloads for local development.

## Language

**Project configuration**:
The TOML document that describes one **project pod**, its workloads, and its project resources.

**Config directory**:
The directory containing the resolved **project configuration** file and the base for its relative paths.

**Project identity**:
The identifier APC uses to recognize a project's managed resources across invocations and directory moves.

**Project state**:
The local record of a **project identity**, ownership of managed outputs, and operations that may need recovery.

**Project pod**:
The pod associated with a single APC project.

**Service**:
A configured long-lived workload in the **project pod**.

**Client**:
A configured on-demand workload that runs in the **project pod** for a custom command invocation.

**Client invocation**:
One execution of a custom command targeting a **Client**, with a temporary container dedicated to that execution.

**Unrecognized container**:
A container in the **project pod** that APC cannot identify as belonging to the project.

**Download**:
A named project configuration entry that identifies a source, a local target, and optionally a directory for the extracted archive contents.
