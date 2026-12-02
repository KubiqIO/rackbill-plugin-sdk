"""Host-facing gRPC behavior of the Python notifier."""

import asyncio
import unittest
from unittest.mock import AsyncMock

from google.protobuf.empty_pb2 import Empty
from grpclib.const import Status
from grpclib.exceptions import GRPCError
from grpclib.health.v1.health_grpc import HealthStub
from grpclib.health.v1.health_pb2 import HealthCheckRequest, HealthCheckResponse
from grpclib.testing import ChannelFor

from main import ExampleNotifier, notifier, notifier_grpc, shared
from runtime import Controller, Health


class RuntimeTests(unittest.IsolatedAsyncioTestCase):
    async def test_email_only_notifier_declines_optional_chat_and_config_calls(self):
        async with ChannelFor([ExampleNotifier()]) as channel:
            client = notifier_grpc.NotifierStub(channel)
            info = await client.DescribeNotifier(notifier.DescribeNotifierRequest(), timeout=2)
            self.assertEqual(list(info.channels), ["email"])
            self.assertFalse(info.supports_member_roles)

            for call, request in (
                (client.ListConfigOptions, shared.ListConfigOptionsRequest(key="channels")),
                (client.GetChatMember, notifier.GetChatMemberRequest(user_id="member-1")),
                (client.ModifyChatMemberRoles, notifier.ModifyChatMemberRolesRequest(
                    user_id="member-1", add_role_ids=["subscriber"],
                )),
            ):
                with self.subTest(request=type(request).__name__):
                    with self.assertRaises(GRPCError) as error:
                        await call(request, timeout=2)
                    self.assertEqual(error.exception.status, Status.UNIMPLEMENTED)

            result = await client.Send(notifier.SendRequest(channel="email"), timeout=2)
            self.assertEqual(result.status, "failed")
            self.assertTrue(result.failure_reason)
            self.assertEqual(result.provider_id, "")

    async def test_health_service_names_and_watch(self):
        async with ChannelFor([Health()]) as channel:
            client = HealthStub(channel)
            for service in ("", "plugin"):
                reply = await client.Check(HealthCheckRequest(service=service))
                self.assertEqual(reply.status, HealthCheckResponse.SERVING)
            with self.assertRaises(GRPCError) as unknown:
                await client.Check(HealthCheckRequest(service="missing"))
            self.assertEqual(unknown.exception.status, Status.NOT_FOUND)
            with self.assertRaises(GRPCError) as unsupported:
                await client.Watch(HealthCheckRequest(service="plugin"), timeout=2)
            self.assertEqual(unsupported.exception.status, Status.UNIMPLEMENTED)

    async def test_shutdown_waits_for_the_rpc_acknowledgement(self):
        stopping = asyncio.Event()
        controller = Controller(stopping)
        interrupted = AsyncMock()
        interrupted.send_trailing_metadata.side_effect = ConnectionError("host disconnected")
        with self.assertRaises(ConnectionError):
            await controller.Shutdown(interrupted)
        self.assertFalse(stopping.is_set())

        retry = AsyncMock()

        def acknowledge():
            retry.send_message.assert_awaited_once_with(Empty())
            self.assertFalse(stopping.is_set())

        retry.send_trailing_metadata.side_effect = acknowledge
        await controller.Shutdown(retry)
        retry.send_trailing_metadata.assert_awaited_once()
        self.assertTrue(stopping.is_set())
