<?php

namespace App\Http\Controllers;

use App\Models\Chirp;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class ChirpController extends Controller
{
    private const int DEFAULT_PAGE_SIZE = 20;

    private const int MAX_PAGE_SIZE = 100;

    private const int MAX_PAGE_NUMBER = 1_000_000;

    private const string CURSOR_KEY = 'cicadel-chirps-benchmark-cursor-key-32bytes!';

    private const int JSON_FLAGS = JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES;

    /** @var array<string, bool> */
    private const array ALLOWED_QUERY_PARAMS = [
        'page' => true,
        'size' => true,
        'order' => true,
        'cursor' => true,
    ];

    /** @var array<string, bool> */
    private const array ALLOWED_ORDERINGS = [
        '' => true,
        'id' => true,
        '-id' => true,
        'created_at' => true,
        '-created_at' => true,
    ];

    public function index(Request $request): JsonResponse
    {
        $queryParams = $request->query();
        foreach ($queryParams as $key => $value) {
            if (! isset(self::ALLOWED_QUERY_PARAMS[$key]) || is_array($value)) {
                return $this->errorResponse(
                    400,
                    'invalid_parameters',
                    'Invalid list parameters',
                    [(string) $key => 'Unknown or repeated parameter'],
                );
            }
        }

        $hasCursor = array_key_exists('cursor', $queryParams);
        if ($hasCursor && (array_key_exists('page', $queryParams) || array_key_exists('order', $queryParams))) {
            return $this->errorResponse(
                400,
                'invalid_parameters',
                'Cursor cannot be combined with page or order',
            );
        }

        $size = self::DEFAULT_PAGE_SIZE;
        if (array_key_exists('size', $queryParams)) {
            $parsedSize = $this->parsePositiveInt((string) ($queryParams['size'] ?? ''), self::MAX_PAGE_SIZE);
            if ($parsedSize === null) {
                return $this->errorResponse(400, 'invalid_parameters', 'Invalid size');
            }
            $size = $parsedSize;
        }

        if ($hasCursor) {
            return $this->indexCursor((string) ($queryParams['cursor'] ?? ''), $size);
        }

        $order = (string) ($queryParams['order'] ?? '');
        if (! isset(self::ALLOWED_ORDERINGS[$order])) {
            return $this->errorResponse(400, 'invalid_parameters', 'Unknown ordering');
        }

        $page = 1;
        if (array_key_exists('page', $queryParams)) {
            $parsedPage = $this->parsePositiveInt((string) ($queryParams['page'] ?? ''), self::MAX_PAGE_NUMBER);
            if ($parsedPage === null) {
                return $this->errorResponse(400, 'invalid_parameters', 'Invalid page');
            }
            $page = $parsedPage;
        }

        $query = Chirp::query()->with('author');

        match ($order) {
            '', 'id' => $query->orderBy('id', 'asc'),
            '-id' => $query->orderBy('id', 'desc'),
            'created_at' => $query->orderBy('created_at', 'asc')->orderBy('id', 'asc'),
            '-created_at' => $query->orderBy('created_at', 'desc')->orderBy('id', 'desc'),
        };

        $paginator = $query->paginate($size, ['*'], 'page', $page);
        if ($page > 1 && $paginator->isEmpty()) {
            return $this->errorResponse(404, 'not_found', 'Not found');
        }

        $results = [];
        foreach ($paginator->items() as $chirp) {
            $results[] = $this->serializeChirp($chirp);
        }

        return $this->jsonResponse([
            'results' => $results,
            'page' => [
                'limit' => $size,
                'offset' => ($page - 1) * $size,
            ],
            'total' => $paginator->total(),
        ]);
    }

    public function show(string $id): JsonResponse
    {
        $chirpId = $this->parsePositiveInt($id, PHP_INT_MAX);
        if ($chirpId === null) {
            return $this->errorResponse(404, 'not_found', 'Not found');
        }

        $chirp = Chirp::query()->with('author')->find($chirpId);
        if ($chirp === null) {
            return $this->errorResponse(404, 'not_found', 'Not found');
        }

        return $this->jsonResponse($this->serializeChirp($chirp));
    }

    private function indexCursor(string $token, int $size): JsonResponse
    {
        $query = Chirp::query()->with('author');

        if ($token !== '') {
            $lastId = $this->verifyCursor($token);
            if ($lastId === null) {
                return $this->errorResponse(400, 'invalid_cursor', 'Invalid cursor');
            }
            $query->where('id', '>', $lastId);
        }

        $rows = $query->orderBy('id', 'asc')->limit($size + 1)->get();
        $more = $rows->count() > $size;
        if ($more) {
            $rows = $rows->slice(0, $size)->values();
        }

        $results = [];
        foreach ($rows as $chirp) {
            $results[] = $this->serializeChirp($chirp);
        }

        $payload = [
            'results' => $results,
            'page' => [
                'limit' => $size,
                'offset' => 0,
            ],
            'total' => 0,
        ];

        if ($more && $rows->isNotEmpty()) {
            $payload['next_cursor'] = $this->signCursor((int) $rows->last()->id);
        }

        return $this->jsonResponse($payload);
    }

    /**
     * @return array<string, mixed>
     */
    private function serializeChirp(Chirp $chirp): array
    {
        $author = $chirp->author;

        return [
            'id' => (int) $chirp->id,
            'body' => $chirp->body,
            'author' => [
                'id' => (int) $author->id,
                'name' => $author->name,
                'username' => $author->username,
            ],
            'created_at' => $chirp->created_at->utc()->format('Y-m-d\TH:i:s\Z'),
            'updated_at' => $chirp->updated_at->utc()->format('Y-m-d\TH:i:s\Z'),
        ];
    }

    private function parsePositiveInt(string $raw, int $max): ?int
    {
        if ($raw === '' || preg_match('/^[1-9][0-9]*$/', $raw) !== 1) {
            return null;
        }

        $value = filter_var($raw, FILTER_VALIDATE_INT);
        if ($value === false || $value < 1 || $value > $max) {
            return null;
        }

        return $value;
    }

    private function signCursor(int $lastId): string
    {
        $raw = json_encode(['id' => (string) $lastId], self::JSON_FLAGS);
        $sig = hash_hmac('sha256', (string) $raw, self::CURSOR_KEY, true);

        return $this->b64UrlEncode((string) $raw).'.'.$this->b64UrlEncode($sig);
    }

    private function verifyCursor(string $token): ?int
    {
        if (strlen($token) > 2048 || ! str_contains($token, '.')) {
            return null;
        }

        $parts = explode('.', $token);
        if (count($parts) !== 2) {
            return null;
        }

        $raw = $this->b64UrlDecode($parts[0]);
        $sig = $this->b64UrlDecode($parts[1]);
        if ($raw === null || $sig === null) {
            return null;
        }

        $expected = hash_hmac('sha256', $raw, self::CURSOR_KEY, true);
        if (! hash_equals($expected, $sig)) {
            return null;
        }

        $payload = json_decode($raw, true);
        if (! is_array($payload) || ! isset($payload['id'])) {
            return null;
        }

        return $this->parsePositiveInt((string) $payload['id'], 1 << 62);
    }

    private function b64UrlEncode(string $data): string
    {
        return rtrim(strtr(base64_encode($data), '+/', '-_'), '=');
    }

    private function b64UrlDecode(string $token): ?string
    {
        $padded = strtr($token, '-_', '+/').str_repeat('=', (4 - (strlen($token) % 4)) % 4);
        $decoded = base64_decode($padded, true);

        return $decoded === false ? null : $decoded;
    }

    /**
     * @param  array<string, mixed>  $data
     */
    private function jsonResponse(array $data, int $status = 200): JsonResponse
    {
        return response()->json($data, $status, [], self::JSON_FLAGS);
    }

    /**
     * @param  array<string, string>|null  $fields
     */
    private function errorResponse(int $status, string $code, string $message, ?array $fields = null): JsonResponse
    {
        $payload = [
            'code' => $code,
            'message' => $message,
        ];

        if ($fields !== null) {
            $payload['fields'] = $fields;
        }

        return $this->jsonResponse($payload, $status);
    }
}
