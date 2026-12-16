# SPDX-License-Identifier: AGPL-3.0-only
"""moto with its queues in order.

SQS gives nothing more of a message group while a message of it is held. moto notes the held groups once, when a
receive begins to wait, and so gives the next message of a group to a receive that was waiting while another took the
first. Here a receive that waits asks again and again without waiting, and what changes a queue goes one at a time.

When several messages of a group are free again, moto also gives the last of them first: it passes over each as long as
another is noted as held. Here those that are free are no longer noted before a receive looks.
"""

import threading
import time

from moto.server import main
from moto.sqs.models import SQSBackend

lock = threading.RLock()


def alone(name):
    inner = getattr(SQSBackend, name)

    def call(*args, **kwargs):
        with lock:
            return inner(*args, **kwargs)

    setattr(SQSBackend, name, call)


for name in ("send_message", "send_message_batch", "delete_message", "delete_message_batch",
             "change_message_visibility", "change_message_visibility_batch"):
    alone(name)

receive = SQSBackend.receive_message


def receive_message(self, queue_name, count, wait_seconds_timeout, visibility_timeout, message_attribute_names=None):
    end = time.monotonic() + (wait_seconds_timeout or 0)
    while True:
        with lock:
            held = self.get_queue(queue_name).pending_messages
            for message in [m for m in held if m.visible]:
                held.discard(message)
            got = receive(self, queue_name, count, 0, visibility_timeout, message_attribute_names)
        if got or time.monotonic() >= end:
            return got
        time.sleep(0.02)


SQSBackend.receive_message = receive_message

main(["-H", "0.0.0.0"])
