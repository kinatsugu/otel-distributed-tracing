"""uvicorn から起動する入り口。`uvicorn inventory.main:app`"""

import os

from inventory import logs, telemetry
from inventory.app import create_app

logs.configure("inventory")
tracer_provider, meter_provider = telemetry.setup(
    "inventory", sample_ratio=float(os.environ.get("SAMPLE_RATIO", "1"))
)
app = create_app(tracer_provider, meter_provider)
