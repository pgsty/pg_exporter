"""Forward one local test database with a fixed propagation delay in each direction."""

import argparse
import asyncio


async def forward(reader, writer, delay):
    loop = asyncio.get_running_loop()
    pending = asyncio.Queue(maxsize=32)

    async def receive():
        while True:
            data = await reader.read(65536)
            await pending.put((loop.time() + delay, data))
            if not data:
                return

    async def deliver():
        while True:
            when, data = await pending.get()
            remaining = when - loop.time()
            if remaining > 0:
                await asyncio.sleep(remaining)
            if not data:
                writer.write_eof()
                return
            writer.write(data)
            await writer.drain()

    async with asyncio.TaskGroup() as group:
        group.create_task(receive())
        group.create_task(deliver())


async def serve(upstream_port, listen_port, rtt_ms):
    delay = rtt_ms / 2000

    async def accept(client, to_client):
        try:
            server, to_server = await asyncio.open_connection("127.0.0.1", upstream_port)
        except OSError:
            to_client.close()
            return
        try:
            async with asyncio.TaskGroup() as group:
                group.create_task(forward(client, to_server, delay))
                group.create_task(forward(server, to_client, delay))
        except* OSError:
            pass
        finally:
            to_client.close()
            to_server.close()

    listener = await asyncio.start_server(accept, "127.0.0.1", listen_port)
    print(listener.sockets[0].getsockname()[1], flush=True)
    async with listener:
        await listener.serve_forever()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--upstream-port", required=True, type=int)
    parser.add_argument("--listen-port", type=int, default=0)
    parser.add_argument("--rtt-ms", required=True, type=float)
    args = parser.parse_args()
    if args.rtt_ms < 0:
        parser.error("RTT must be nonnegative")
    try:
        asyncio.run(serve(args.upstream_port, args.listen_port, args.rtt_ms))
    except KeyboardInterrupt:
        pass
