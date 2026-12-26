# APC domain

APC describes and manages a project pod and its configured workloads for local development.

## Language

**Project configuration**:
The TOML document that describes one **project pod**, its workloads, and its project resources.

**Config directory**:
The directory containing the resolved **project configuration** file and the base for its relative paths.

**Working directory**:
The directory from which the developer invokes APC.

**Project state**:
The local record of certificate and **Download** operations and outputs that may need recovery.

**Project CA**:
The root certificate authority that signs the project's **Service certificates**.

**Project CA certificate**:
The public root certificate of the **Project CA**. It is the certificate a trust store uses to trust the project's **Service certificates**.

**Service certificate**:
A leaf certificate issued by the **Project CA** for a configured **Service**.

**Project pod**:
The APC-managed pod in the selected Podman store with the name specified in the **project configuration**.

**Service**:
A configured long-lived workload in the **project pod**.

**Custom command**:
A named operation defined in the **project configuration** that runs on the host, in a **Service**, or in a **Client**.

**Argument label**:
The name shown in help for a required or optional argument to a **custom command**.

**Client**:
A configured on-demand workload that runs in the **project pod** for a **custom command** invocation.

**Client invocation**:
One execution of a **custom command** targeting a **Client**, with a temporary container dedicated to that execution.

**Environment reference**:
A placeholder for the value of an environment variable explicitly assigned in the **project configuration** of a named **Service** or **Client**.

**Download**:
A named project configuration entry that identifies a source, a local target, and optionally a directory for the extracted archive contents.
