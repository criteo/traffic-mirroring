# traffic-mirroring

traffic-mirroring is a tool to mirror HTTP request for continuous testing and benchmarking, replayable logging...

Its modular architecture makes it easy to build powerful pipelines that fit specific needs.

## Configuration

`traffic-mirroring -c config.json` reads a JSON object:

| Key           | Value                                                                                       |
| ------------- | ------------------------------------------------------------------------------------------- |
| `pipeline`    | Required. The list of modules requests flow through, in order                               |
| `listen_addr` | Optional. `<ip>:<port>` of the HTTP server for `/metrics`, `/health` and the web UI (`/web/`) |

A file holding only the list of modules is accepted too, as the pipeline.

Each module is an object with a `type`, a `config` and an optional `name`, which labels its metrics
and its node in the web UI (default: `<type>.<n>`).

## Example pipelines

### Simple

A simple pipeline that takes requests from HAProxy and sends them to a test server.

![simple](https://github.com/criteo/traffic-mirroring/raw/master/docs/simple.png)

`config.json` :

```json
{
  "listen_addr": "127.0.0.1:8080",
  "pipeline": [
    {
      "type": "source.haproxy_spoe",
      "config": {
        "listen_addr": "127.0.0.1:9999"
      }
    },
    {
      "type": "sink.http",
      "config": {
        "timeout": "1s",
        "target_url": "http://127.0.0.1:8002"
      }
    }
  ]
}
```

### With Kafka

A more complex use case. In this example we use two pipelines:

- The first one takes requests from HAProxy and sends them to a Kafka queue
- The second one reads the message from Kafka, and both writes them to disk for storage and sends them to a test server

![kafka](https://github.com/criteo/traffic-mirroring/raw/master/docs/kafka.png)

## Modules

### Source

#### source.haproxy_spoe

Uses HAProxy SPOE to receive request data. See test/haproxy for an example HAProxy configuration.

Example:

```json
{
  "type": "source.haproxy_spoe",
  "config": {
    "listen_addr": "127.0.0.1:9999"
  }
}
```

| Param           | Value                                    |
| --------------- | ---------------------------------------- |
| `listen_addr`   | Can be `<ip>:<port>` or `@<socket_file>` |
| `idle_timeout`  | Idle timeout of SPOE connections: a duration (`"30s"`) or a number of seconds. Default: 30 seconds |
| `mapping`       | See Mapping                              |

Requests get the time they were received. A request with an argument that can't be mapped (for example a
method traffic-mirroring doesn't know, such as `PROPFIND`) is dropped and counted in
`spoe_invalid_messages_total`.

##### Large bodies

HAProxy only sends the part of `req.body` that fits in its buffer and in a SPOE frame, both limited by
`tune.bufsize` (16 KiB by default): a larger body is cut without any error, at about `tune.bufsize` minus
the size of the other arguments (`headers` mostly). The request still reaches its backend unchanged, only
the mirrored copy is affected. With `tune.bufsize 33792`, bodies stop at about 32.4 KiB, and the mirroring
targets receive a request whose `Content-Length` matches the cut body.

A request whose body is shorter than its `Content-Length` is therefore dropped and counted in
`spoe_truncated_bodies_total`. A request without `Content-Length` (chunked) can't be checked and is mirrored
as received.

To mirror larger bodies, raise `tune.bufsize`, which costs memory on every connection of the HAProxy
instance.

##### Mapping

This config key allows to customize the mapping between SPOE arguments and traffic-mirroring, and add metas to the request.
Left side is the SPOE name, right side is traffic-mirroring.
User provided values will be merged with :

```json
{
  "method": "method",
  "ver": "ver",
  "path": "path",
  "headers": "headers",
  "body": "body"
}
```

Meta can be added like so :

```json
{
  "my_spoe_var": "meta.my_spoe_var"
}
```

SPOE strings, binaries and IP addresses become string metas, integers become int metas, booleans bool metas.

#### source.pcap

Captures and decodes plain-text HTTP/1.x requests sent to a port of a network interface, reassembling each
TCP connection. Requires root privileges.

Example:

```json
{
  "type": "source.pcap",
  "config": {
    "interface": "lo",
    "port": 80
  }
}
```

| Param       | Value                                      |
| ----------- | ------------------------------------------ |
| `interface` | Required. Network interface to capture on  |
| `port`      | Required. Destination TCP port to capture  |

### Sinks

#### sink.http

Sends the incoming requests to the specified URL (or an [expression](#expressions)), with their method,
path, headers and body. Mind that this mirrors cookies and authorization headers to the target.

The `Host` header is the host of the target URL, so that load balancers route the request to the target.
Pass the original host in another header, such as `X-Real-Host`, if the target needs it.

Example:

```json
{
  "type": "sink.http",
  "config": {
    "timeout": "1s",
    "target_url": "http://127.0.0.1:8002"
  }
}
```
or
```json
{
  "type": "sink.http",
  "config": {
    "follow_redirects": true,
    "timeout": "1s",
    "target_url": "{req.meta.target.string}"
  }
}
```



| Param              | Value                                                       |
| ------------------ | ----------------------------------------------------------- |
| `target_url`       | URL to send the requests to. The request path is appended to it |
| `timeout`          | Requests timeout. Ex: `1s`, `200ms`, `1m30s`                |
| `parallel`         | How many requests to send in parallel. Default: 10          |
| `follow_redirects` | Follow HTTP redirections. Default: False                    |

#### sink.file

Appends the requests to a file, created readable by its owner only (`0600`): it holds whole requests,
cookies and authorization headers included.

Example:

```json
{
  "type": "sink.file",
  "config": {
    "path": "/tmp/my_file",
    "format": "json"
  }
}
```

| Param         | Value                                                |
| ------------- | ---------------------------------------------------- |
| `path`        | Required. Path of the file. It can't depend on the request |
| `format`      | How to encode requests: `json` (one JSON object per line, the protobuf JSON mapping with the proto field names) or `proto` (each request prefixed with its size as a uvarint) |
| `buffer_size` | Buffer n bytes before writing to file. Default: 1024 |

### Control

#### control.fanout

Duplicates messages to all its children. This allows to both write requests to a file and send them in http for example.

Example:

```json
{
  "type": "control.fanout",
  "config": [
    {
      "type": "sink.file",
      "config": { ... }
    },
    {
      "type": "sink.http",
      "config": { ... }
    }
  ]
}
```

#### control.decouple

traffic-mirroring is blocking, meaning a slow sink will slow down upstream modules. While this is useful when reading from a database for example, there are situations where it is preferable to drop requests instead if the output is struggling. Dropped requests are counted in `decouple_dropped_total`.

In the following example we decouple the sink from the source to avoid slowing down haproxy :

```json
[
  {
    "type": "source.haproxy_spoe",
    "config": {
      "listen_addr": "127.0.0.1:9999"
    }
  },
  {
    "type": "control.decouple",
    "config": {
      "queue_size": 500
    }
  },
  {
    "type": "sink.http",
    "config": {
      "timeout": "1s",
      "target_url": "http://127.0.0.1:8002"
    }
  }
]
```

| Param   | Value                                                 |
| ------- | ----------------------------------------------------- |
| `quiet`      | Do not log dropped messages summary. Default: `false` |
| `queue_size` | Size of the output queue. Default: `100` |

#### control.rate_limit

Rate limits the flow of requests to the specified value. Note that this will block upstream modules, to drop requests exceeding, use a [`control.decouple`](#controldecouple).

In the following example we use a `control.rate_limit` in coordination with a `control.decouple` to perform rate limiting without slowing down haproxy :

```json
[
  {
    "type": "source.haproxy_spoe",
    "config": {
      "listen_addr": "127.0.0.1:9999"
    }
  },
  {
    "type": "control.decouple",
    "config": {}
  },
  {
    "type": "control.rate_limit",
    "config": {
      "rps": 300
    }
  },
  {
    "type": "sink.http",
    "config": {
      "timeout": "1s",
      "target_url": "http://127.0.0.1:8002"
    }
  }
]
```

| Param | Value                       |
| ----- | --------------------------- |
| `rps` | Required. Maximum requests per second, a positive number or an [expression](#expressions) evaluated for each request (a request whose value isn't positive is dropped) |

#### control.split_by

Splits the requests into multiple pipelines based on an arbitrary value. This is useful for example to apply rate limiting on a per-host basis.

In the following example we will do just that :

```json
[
  {
    "type": "source.haproxy_spoe",
    "config": {
      "listen_addr": "127.0.0.1:9999"
    }
  },
  {
    "type": "control.split_by",
    "config": {
      "expr": "{req.header('Host')}",
      "pipeline": {
        "type": "control.seq",
        "config": [
          {
            "type": "control.decouple",
            "config": {}
          },
          {
            "type": "control.rate_limit",
            "config": {
              "rps": "{req.meta.rps.int}"
            }
          }
        ]
      }
    }
  },
  {
    "type": "sink.http",
    "config": {
      "timeout": "1s",
      "target_url": "http://127.0.0.1:8002"
    }
  }
]
```

| Param      | Value                                                                                          |
| ---------- | ---------------------------------------------------------------------------------------------- |
| `expr`     | [Expression](#expressions) whose value selects the pipeline                                   |
| `pipeline` | Module (often a `control.seq`) created for each value; dropped after a minute without requests |

Pipelines created for different values share the module names, and so the metric labels.

### Other modules

- `control.seq`: runs the modules of its config, a list, in sequence. The top-level pipeline is one.
- `control.identity`: passes requests through.

## Expressions

String values written `{...}` are [CEL](https://github.com/google/cel-spec) expressions evaluated on the
request, `req`, and can be mixed with text: `"http://{req.meta.target.string}:8080"`.

- Fields: `req.method`, `req.path`, `req.http_version`, `req.body`.
- `req.header("Host")`: first value of a header, `""` when the request doesn't have it.
- Metas: `req.meta.<name>.string`, `req.meta.<name>.int`, `req.meta.<name>.bool`.
- Constants: `GET`, `POST`... and `HTTP1_0`, `HTTP1_1`, `HTTP2`, for example `{req.method == POST}`.

## Metrics

With `listen_addr` set, `/metrics` exposes, labelled by module name:

| Metric                                  | Meaning                                                  |
| --------------------------------------- | -------------------------------------------------------- |
| `requests_total`                        | Requests handled by each module                          |
| `http_response_total{status_code}`      | Responses received by `sink.http`                        |
| `http_response_time_seconds`            | Response time histogram of `sink.http`                   |
| `file_written_bytes_total`              | Bytes written by `sink.file`                             |
| `decouple_dropped_total`                | Requests dropped by `control.decouple`                   |
| `spoe_invalid_messages_total`           | SPOE messages and malformed frames dropped by `source.haproxy_spoe` |
| `spoe_truncated_bodies_total`           | Requests dropped by `source.haproxy_spoe` because HAProxy cut their body |

## Integration tests

`test/integration` runs the agent against a real HAProxy: a sender sends
requests through HAProxy to an origin, HAProxy mirrors them over SPOE to
the agent, and the agent replays them to test targets. The tests cover
request fidelity, body integrity under load, meta routing, fanout, the file
sink, decouple, rate limiting, split_by, Unix sockets, metrics, and client
traffic when the agent or the target fails.

They use the `haproxy` binary from `PATH`, or a Docker image:

```sh
go test -tags integration ./test/integration/
HAPROXY_IMAGE=haproxy:3.2 go test -tags integration ./test/integration/
```
