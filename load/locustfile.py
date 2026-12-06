import itertools
import os
import time
from datetime import datetime, timezone

from locust import FastHttpUser, constant_throughput, task

REPLAYS_PER_SAMPLE = 999

# All users in this Locust process share the request sequence.
base_us = time.time_ns() // 1000
sequence = itertools.count()
replay_enabled = os.environ.get("REPLAY") == "1"
requests_per_sample = REPLAYS_PER_SAMPLE + 1 if replay_enabled else 1


class TelemetryClient(FastHttpUser):
    wait_time = constant_throughput(5)

    @task
    def analyze(self):
        event, replay_index = divmod(next(sequence), requests_per_sample)
        seconds, micros = divmod(base_us + event, 1_000_000)

        timestamp = datetime.fromtimestamp(seconds, timezone.utc).replace(microsecond=micros)
        value = 450 if event % 97 == 70 else 285 + event % 31
        payload = {"timestamp": timestamp.isoformat(), "cpu": 45, "rps": value}
        name = "/analyze replay" if replay_index else "/analyze"
        self.post_sample(payload, name)

    def post_sample(self, payload, name):
        with self.client.post("/analyze", json=payload, name=name, catch_response=True) as response:
            if response.status_code == 200 and "previous_samples" not in response.json():
                response.failure("missing analysis result")
