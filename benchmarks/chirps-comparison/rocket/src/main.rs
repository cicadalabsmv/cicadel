mod entities;

use chrono::{DateTime, Utc};
use entities::{author, chirp};
use rocket::http::Status;
use rocket::serde::json::Json;
use rocket::{State, catch, catchers, get, routes};
use sea_orm::{
    ConnectOptions, Database, DatabaseConnection, EntityTrait, PaginatorTrait, QueryOrder,
    QuerySelect,
};
use serde::Serialize;
use std::env;

const DEFAULT_HOST: &str = "127.0.0.1";
const DEFAULT_PORT: u16 = 18084;
const DEFAULT_DATABASE_URL: &str =
    "postgres://postgres@127.0.0.1:5432/bench_chirps?sslmode=disable";
const DEFAULT_MAX_OPEN_CONNS: u32 = 50;
const DEFAULT_MIN_CONNS: u32 = 10;
const DEFAULT_WORKERS: usize = 1;
const DEFAULT_LOG_LEVEL: &str = "off";
const DEFAULT_PROFILE: &str = "release";

const DEFAULT_PAGE_SIZE: i64 = 20;
const MAX_PAGE_SIZE: i64 = 100;
const MAX_PAGE_NUMBER: i64 = 1_000_000;

#[derive(Serialize)]
struct AuthorOutput {
    id: i64,
    name: String,
    username: String,
}

#[derive(Serialize)]
struct ChirpOutput {
    id: i64,
    body: String,
    author: AuthorOutput,
    created_at: DateTime<Utc>,
    updated_at: DateTime<Utc>,
}

#[derive(Serialize)]
struct PageMeta {
    limit: i64,
    offset: i64,
}

#[derive(Serialize)]
struct ListEnvelope {
    results: Vec<ChirpOutput>,
    page: PageMeta,
    total: u64,
}

#[derive(Serialize)]
struct ApiError {
    code: &'static str,
    message: &'static str,
}

type ApiResult<T> = Result<Json<T>, (Status, Json<ApiError>)>;

fn api_error(status: Status, code: &'static str, message: &'static str) -> (Status, Json<ApiError>) {
    (status, Json(ApiError { code, message }))
}

fn internal_error() -> (Status, Json<ApiError>) {
    api_error(
        Status::InternalServerError,
        "internal_error",
        "Internal server error",
    )
}

fn to_chirp_output(chirp: chirp::Model, author: author::Model) -> ChirpOutput {
    ChirpOutput {
        id: chirp.id,
        body: chirp.body,
        author: AuthorOutput {
            id: author.id,
            name: author.name,
            username: author.username,
        },
        created_at: chirp.created_at,
        updated_at: chirp.updated_at,
    }
}

fn parse_positive_i64(raw: &str, max: i64) -> Option<i64> {
    if raw.is_empty() || !raw.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    if raw.len() > 1 && raw.starts_with('0') {
        return None;
    }
    let n = raw.parse::<i64>().ok()?;
    if n < 1 || n > max {
        return None;
    }
    Some(n)
}

#[derive(Copy, Clone)]
enum ChirpOrder {
    IdAsc,
    IdDesc,
    CreatedAtAsc,
    CreatedAtDesc,
}

#[get("/chirps?<page>&<size>&<order>")]
async fn list_chirps(
    db: &State<DatabaseConnection>,
    page: Option<&str>,
    size: Option<&str>,
    order: Option<&str>,
) -> ApiResult<ListEnvelope> {
    let page_num = match page {
        None | Some("") => 1,
        Some(raw) => match parse_positive_i64(raw, MAX_PAGE_NUMBER) {
            Some(n) => n,
            None => {
                return Err(api_error(
                    Status::BadRequest,
                    "invalid_parameters",
                    "Invalid page",
                ));
            }
        },
    };

    let page_size = match size {
        None | Some("") => DEFAULT_PAGE_SIZE,
        Some(raw) => match parse_positive_i64(raw, MAX_PAGE_SIZE) {
            Some(n) => n,
            None => {
                return Err(api_error(
                    Status::BadRequest,
                    "invalid_parameters",
                    "Invalid size",
                ));
            }
        },
    };

    let ordering = match order {
        None | Some("") | Some("id") => ChirpOrder::IdAsc,
        Some("-id") => ChirpOrder::IdDesc,
        Some("created_at") => ChirpOrder::CreatedAtAsc,
        Some("-created_at") => ChirpOrder::CreatedAtDesc,
        Some(_) => {
            return Err(api_error(
                Status::BadRequest,
                "invalid_parameters",
                "Unknown ordering",
            ));
        }
    };

    let offset = (page_num - 1) * page_size;

    let total = chirp::Entity::find()
        .count(db.inner())
        .await
        .map_err(|_| internal_error())?;

    let results = if total > 0 && (offset as u64) < total {
        let query = match ordering {
            ChirpOrder::IdAsc => chirp::Entity::find().order_by_asc(chirp::Column::Id),
            ChirpOrder::IdDesc => chirp::Entity::find().order_by_desc(chirp::Column::Id),
            ChirpOrder::CreatedAtAsc => chirp::Entity::find()
                .order_by_asc(chirp::Column::CreatedAt)
                .order_by_asc(chirp::Column::Id),
            ChirpOrder::CreatedAtDesc => chirp::Entity::find()
                .order_by_desc(chirp::Column::CreatedAt)
                .order_by_desc(chirp::Column::Id),
        };

        let rows = query
            .find_also_related(author::Entity)
            .offset(offset as u64)
            .limit(page_size as u64)
            .all(db.inner())
            .await
            .map_err(|_| internal_error())?;

        rows.into_iter()
            .map(|(chirp_model, author_opt)| {
                let author_model = author_opt.ok_or_else(internal_error)?;
                Ok(to_chirp_output(chirp_model, author_model))
            })
            .collect::<Result<Vec<_>, _>>()?
    } else {
        Vec::new()
    };

    Ok(Json(ListEnvelope {
        results,
        page: PageMeta {
            limit: page_size,
            offset,
        },
        total,
    }))
}

#[get("/chirps/<raw_id>")]
async fn detail_chirp(db: &State<DatabaseConnection>, raw_id: &str) -> ApiResult<ChirpOutput> {
    let id = match parse_positive_i64(raw_id, i64::MAX) {
        Some(n) => n,
        None => return Err(api_error(Status::NotFound, "not_found", "Not found")),
    };

    let row = chirp::Entity::find_by_id(id)
        .find_also_related(author::Entity)
        .one(db.inner())
        .await
        .map_err(|_| internal_error())?;

    match row {
        Some((chirp_model, Some(author_model))) => {
            Ok(Json(to_chirp_output(chirp_model, author_model)))
        }
        Some((_, None)) => Err(internal_error()),
        None => Err(api_error(Status::NotFound, "not_found", "Not found")),
    }
}

#[catch(404)]
fn not_found() -> Json<ApiError> {
    Json(ApiError {
        code: "not_found",
        message: "Not found",
    })
}

fn env_string(keys: &[&str], fallback: &str) -> String {
    for key in keys {
        if let Ok(val) = env::var(key) {
            let trimmed = val.trim();
            if !trimmed.is_empty() {
                return trimmed.to_owned();
            }
        }
    }
    fallback.to_owned()
}

fn env_parse<T>(keys: &[&str], fallback: T, min: T) -> T
where
    T: std::str::FromStr + PartialOrd + Copy + std::fmt::Display,
{
    for key in keys {
        if let Ok(val) = env::var(key) {
            let trimmed = val.trim();
            if trimmed.is_empty() {
                continue;
            }
            match trimmed.parse::<T>() {
                Ok(n) if n >= min => return n,
                _ => {
                    eprintln!("invalid {key}={trimmed:?}, using default {fallback}");
                    return fallback;
                }
            }
        }
    }
    fallback
}

fn main() {
    let host = env_string(&["HOST", "ROCKET_ADDRESS"], DEFAULT_HOST);
    let port = env_parse(&["PORT", "ROCKET_PORT"], DEFAULT_PORT, 1u16);
    let database_url = env_string(&["DATABASE_URL"], DEFAULT_DATABASE_URL);
    let max_open_conns = env_parse(&["MAX_OPEN_CONNS"], DEFAULT_MAX_OPEN_CONNS, 1u32);
    let min_conns = max_open_conns.min(DEFAULT_MIN_CONNS);
    let workers = env_parse(&["ROCKET_WORKERS"], DEFAULT_WORKERS, 1usize);
    let log_level = env_string(&["ROCKET_LOG_LEVEL"], DEFAULT_LOG_LEVEL);
    let profile = env_string(&["ROCKET_PROFILE"], DEFAULT_PROFILE);

    let rt = rocket::tokio::runtime::Builder::new_multi_thread()
        .worker_threads(workers)
        .enable_all()
        .build()
        .unwrap_or_else(|err| {
            eprintln!("build tokio runtime: {err}");
            std::process::exit(1);
        });

    rt.block_on(async move {
        let mut connect_opts = ConnectOptions::new(database_url);
        connect_opts
            .max_connections(max_open_conns)
            .min_connections(min_conns)
            .sqlx_logging(false)
            .test_before_acquire(false);

        let db = Database::connect(connect_opts).await.unwrap_or_else(|err| {
            eprintln!("connect postgres: {err}");
            std::process::exit(1);
        });

        let figment = rocket::Config::figment()
            .select(profile.as_str())
            .merge(("address", host.as_str()))
            .merge(("port", port))
            .merge(("workers", workers))
            .merge(("log_level", log_level.as_str()))
            .merge(("cli_colors", false));

        let rocket = rocket::custom(figment)
            .manage(db)
            .mount("/api/v1", routes![list_chirps, detail_chirp])
            .register("/", catchers![not_found]);

        eprintln!(
            "chirps-rocket listening on {host}:{port} (workers={workers} pool={min_conns}..{max_open_conns} orm=sea-orm profile={profile} log_level={log_level})"
        );

        if let Err(err) = rocket.launch().await {
            eprintln!("rocket launch error: {err}");
            std::process::exit(1);
        }
    });
}
