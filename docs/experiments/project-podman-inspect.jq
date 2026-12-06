# Keep selected fields and preserve their presence, nulls and types.
def fields($keys):
    with_entries(select(.key as $key | $keys | index($key)));

def one:
    if type == "array" and length == 1 then .[0]
    elif type == "object" then .
    else error("expected a single inspect object")
    end;

def pod:
    fields(["Id", "Name", "Labels", "InfraContainerID", "Containers", "InfraConfig"])
    | (.InfraConfig | objects) |= fields(["PortBindings"])
    | (.Containers | arrays) |= sort_by(.Name);

def container:
    fields(["Id", "Name", "Pod", "IsInfra", "Image", "ImageName", "ImageDigest",
            "Path", "Args", "Mounts", "Config", "HostConfig", "NetworkSettings"])
    | (.Mounts | arrays) |= sort_by(.Destination)
    | (.Mounts[]? | select(.Type == "volume") | .Source | strings) |=
        (if test("/volumes/") then sub("^.*/volumes/"; "/fixture/storage/volumes/")
         else "/fixture/storage/<volume>" end)
    | (.Config | objects) |= (
        fields(["Labels", "Cmd", "Entrypoint", "Env", "CreateCommand"])
        | if has("Env") and (.Env | type == "array") then
            .Env |= (map(select(test("^APC_(OVERRIDE|INHERITED|EMPTY)="))) | sort)
          else . end
        | if has("CreateCommand") and (.CreateCommand | type == "array") then
            # Keep only argv from the synthetic create invocation onward.
            (.CreateCommand | index("create")) as $offset
            | if $offset == null then del(.CreateCommand)
              else .CreateCommand |= .[$offset:] end
          else . end
    )
    | (.HostConfig | objects) |= fields(["Binds", "PortBindings"])
    | (.HostConfig.Binds | arrays) |= sort
    | (.NetworkSettings | objects) |= fields(["Ports"]);

# Consistently replace generated IDs and digests with same-width synthetic values.
# Number them in first encounter order to preserve equality across objects.
def anonymize_ids:
    def id_pattern: "^(sha256:)?[0-9a-f]{64}$";
    (reduce (.. | strings | select(test(id_pattern)) | sub("^sha256:"; "")) as $id
        ({count: 0, ids: {}};
         if .ids[$id] then .
         else .count += 1 | .ids[$id] = (("0" * 64 + (.count | tostring))[-64:])
         end)) as $mapping
    | walk(if type == "string" and test(id_pattern) then
               sub("(?<id>[0-9a-f]{64})$"; $mapping.ids[.id])
           else . end);

{
    metadata: {
        client: ($version[0].Client | fields(["Version", "APIVersion", "OsArch"])),
        server: ($version[0].Server | if . == null then null
                 else fields(["Version", "APIVersion", "OsArch"]) end),
        backend: ($info[0] | {
            version: .version.Version, os: .host.os, arch: .host.arch, kernel: .host.kernel,
            distribution: .host.distribution, rootless: .host.security.rootless,
            network: .host.networkBackend, storage: .store.graphDriverName,
            runtime: .host.ociRuntime.name
        }),
        podInspectType: ($pods[0] | type),
        containerInspectType: ($containers[0] | type)
    },
    pods: [$pods[] | one | pod],
    containers: [$containers[] | one | container],
    retaggedImage: ($retagged[0] | one | fields(["Id", "RepoTags"]) | (.RepoTags | arrays) |= sort)
}
| walk(if type == "string" then split($scratch) | join("/fixture/project") else . end)
| anonymize_ids
