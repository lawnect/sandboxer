<p align="center"><b>English</b> · <a href="README.ko.md">한국어</a></p>

# Host protocol

[`HOST.md`](HOST.md) is the reference for the public host protocol (version 1): how a host application and the sandbox page start a session, run commands, files and browser actions, share control with the user, and open the network. [`host.v1.schema.json`](host.v1.schema.json) is the JSON Schema of every message, and [`host.v1.ts`](host.v1.ts) holds the same tables and checks as TypeScript, shared by the page and the reference [SDK](../sdk/README.md). Tests keep the schema and the TypeScript in step. Try it with the [minimal host](../examples/minimal-host/README.md).

[`GUEST-AGENT.md`](GUEST-AGENT.md) and [`guest-agent.v1.schema.json`](guest-agent.v1.schema.json) describe the internal protocol between the sandbox page and the guest agent daemon. It is not the host protocol: host applications do not speak it, and it may change from one release to the next.
