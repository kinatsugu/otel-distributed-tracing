FROM python:3.13-slim
RUN pip install --no-cache-dir uv==0.11.32
WORKDIR /app
ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy
COPY pyproject.toml uv.lock .python-version ./
RUN uv sync --locked --no-dev --no-install-project
COPY src ./src
RUN uv sync --locked --no-dev
USER nobody
EXPOSE 8000
CMD ["/app/.venv/bin/uvicorn", "inventory.main:app", "--host", "0.0.0.0", "--port", "8000", "--no-access-log"]
