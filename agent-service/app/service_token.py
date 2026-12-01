import os


def service_token(token: str | None = None) -> str:
    if token is None:
        token = os.environ.get("INTERNAL_SERVICE_TOKEN", "")
    if not token or token == "CHANGE_ME" or any(not 33 <= ord(char) <= 126 for char in token):
        raise RuntimeError("INTERNAL_SERVICE_TOKEN must be configured")
    return token
