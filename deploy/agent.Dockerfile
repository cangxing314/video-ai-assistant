FROM python:3.14-slim
ARG REVISION
LABEL org.opencontainers.image.revision=${REVISION}
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
WORKDIR /app
COPY requirements-dev.lock.txt ./
RUN python -m pip install --no-cache-dir -r requirements-dev.lock.txt
COPY agent-service/app/ /app/app/
USER 10001:10001
CMD ["python", "-m", "uvicorn", "app.main:create_app", "--factory", "--host", "127.0.0.1", "--port", "8000"]
