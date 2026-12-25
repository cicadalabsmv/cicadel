import base64
import hashlib
import hmac
import json
from datetime import timezone

from django.conf import settings
from django.core.paginator import EmptyPage, Paginator
from django.http import JsonResponse
from django.views.decorators.http import require_http_methods

from .models import Chirp

DEFAULT_PAGE_SIZE = 20
MAX_PAGE_SIZE = 100
MAX_PAGE_NUMBER = 1_000_000
ALLOWED_QUERY_PARAMS = frozenset({"page", "size", "order", "cursor"})
ORDERING_MAP = {
    "": ("id",),
    "id": ("id",),
    "-id": ("-id",),
    "created_at": ("created_at", "id"),
    "-created_at": ("-created_at", "-id"),
}
CURSOR_KEY = b"cicadel-chirps-benchmark-cursor-key-32bytes!"
JSON_COMPACT = {"separators": (",", ":")}


def _json_response(data: dict, status: int = 200) -> JsonResponse:
    return JsonResponse(data, status=status, json_dumps_params=JSON_COMPACT)


def _error_response(status: int, code: str, message: str, fields: dict | None = None) -> JsonResponse:
    payload: dict = {"code": code, "message": message}
    if fields:
        payload["fields"] = fields
    return _json_response(payload, status=status)


def _format_utc(dt) -> str:
    return dt.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")


def _serialize_chirp(chirp: Chirp) -> dict:
    author = chirp.author
    return {
        "id": chirp.id,
        "body": chirp.body,
        "author": {
            "id": author.id,
            "name": author.name,
            "username": author.username,
        },
        "created_at": _format_utc(chirp.created_at),
        "updated_at": _format_utc(chirp.updated_at),
    }


def _base_queryset():
    if settings.BENCH_AUTHOR_LOAD == "prefetch_related":
        return Chirp.objects.prefetch_related("author")
    return Chirp.objects.select_related("author")


def _parse_positive_int(raw: str, maximum: int) -> int | None:
    if not raw or not raw.isdigit():
        return None
    value = int(raw)
    if value < 1 or value > maximum or str(value) != raw:
        return None
    return value


def _b64url_encode(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode("ascii")


def _b64url_decode(token: str) -> bytes:
    padding = "=" * (-len(token) % 4)
    return base64.urlsafe_b64decode(token + padding)


def _sign_cursor(last_id: int) -> str:
    raw = json.dumps({"id": str(last_id)}, separators=(",", ":")).encode("utf-8")
    sig = hmac.new(CURSOR_KEY, raw, hashlib.sha256).digest()
    return f"{_b64url_encode(raw)}.{_b64url_encode(sig)}"


def _verify_cursor(token: str) -> int | None:
    if len(token) > 2048 or "." not in token:
        return None
    parts = token.split(".")
    if len(parts) != 2:
        return None
    try:
        raw = _b64url_decode(parts[0])
        sig = _b64url_decode(parts[1])
    except Exception:
        return None
    expected = hmac.new(CURSOR_KEY, raw, hashlib.sha256).digest()
    if not hmac.compare_digest(sig, expected):
        return None
    try:
        payload = json.loads(raw.decode("utf-8"))
        return _parse_positive_int(str(payload.get("id", "")), 1 << 62)
    except Exception:
        return None


@require_http_methods(["GET", "HEAD"])
def chirp_list(request):
    query = request.GET
    for key in query.keys():
        if key not in ALLOWED_QUERY_PARAMS or len(query.getlist(key)) != 1:
            return _error_response(
                400,
                "invalid_parameters",
                "Invalid list parameters",
                {key: "Unknown or repeated parameter"},
            )

    has_cursor = "cursor" in query
    if has_cursor and ("page" in query or "order" in query):
        return _error_response(
            400,
            "invalid_parameters",
            "Cursor cannot be combined with page or order",
        )

    size = DEFAULT_PAGE_SIZE
    if "size" in query:
        parsed_size = _parse_positive_int(query["size"], MAX_PAGE_SIZE)
        if parsed_size is None:
            return _error_response(400, "invalid_parameters", "Invalid size")
        size = parsed_size

    qs = _base_queryset()

    if has_cursor:
        token = query["cursor"]
        if token != "":
            last_id = _verify_cursor(token)
            if last_id is None:
                return _error_response(400, "invalid_cursor", "Invalid cursor")
            qs = qs.filter(id__gt=last_id)
        rows = list(qs.order_by("id")[: size + 1])
        more = len(rows) > size
        if more:
            rows = rows[:size]
        payload = {
            "results": [_serialize_chirp(c) for c in rows],
            "page": {"limit": size, "offset": 0},
            "total": 0,
        }
        if more and rows:
            payload["next_cursor"] = _sign_cursor(rows[-1].id)
        return _json_response(payload)

    order_raw = query.get("order", "")
    order_fields = ORDERING_MAP.get(order_raw)
    if order_fields is None:
        return _error_response(400, "invalid_parameters", "Unknown ordering")

    page_num = 1
    if "page" in query:
        parsed_page = _parse_positive_int(query["page"], MAX_PAGE_NUMBER)
        if parsed_page is None:
            return _error_response(400, "invalid_parameters", "Invalid page")
        page_num = parsed_page

    paginator = Paginator(qs.order_by(*order_fields), size)
    total = paginator.count
    try:
        page_obj = paginator.page(page_num)
    except EmptyPage:
        return _error_response(404, "not_found", "Not found")

    return _json_response(
        {
            "results": [_serialize_chirp(c) for c in page_obj.object_list],
            "page": {
                "limit": size,
                "offset": (page_num - 1) * size,
            },
            "total": total,
        }
    )


@require_http_methods(["GET", "HEAD"])
def chirp_detail(request, chirp_id: int):
    if chirp_id < 1:
        return _error_response(404, "not_found", "Not found")
    try:
        chirp = _base_queryset().get(pk=chirp_id)
    except Chirp.DoesNotExist:
        return _error_response(404, "not_found", "Not found")
    return _json_response(_serialize_chirp(chirp))


def not_found_handler(request, exception=None):
    return _error_response(404, "not_found", "Not found")
