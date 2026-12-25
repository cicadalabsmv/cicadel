use laravel::axum::extract::RawQuery;
use laravel::prelude::*;
use laravel::time::Timestamp;
use serde::ser::SerializeSeq;
use serde::{Serialize, Serializer};

use crate::models::Chirp;

#[laravel::query]
pub struct ListQuery {
    #[default = 20]
    pub size: u64,
    pub order: Option<String>,
}

#[derive(Serialize)]
struct AuthorView<'a> {
    id: i64,
    name: &'a str,
    username: &'a str,
}

#[derive(Serialize)]
struct ChirpView<'a> {
    id: i64,
    body: &'a str,
    author: AuthorView<'a>,
    created_at: &'a Timestamp,
    updated_at: &'a Timestamp,
}

impl<'a> From<&'a Chirp> for ChirpView<'a> {
    fn from(chirp: &'a Chirp) -> Self {
        Self {
            id: chirp.id,
            body: chirp.body.as_str(),
            author: AuthorView {
                id: chirp.author.id,
                name: chirp.author.name.as_str(),
                username: chirp.author.username.as_str(),
            },
            created_at: &chirp.created_at,
            updated_at: &chirp.updated_at,
        }
    }
}

pub struct ChirpJson(pub Chirp);

impl Serialize for ChirpJson {
    fn serialize<S>(&self, serializer: S) -> Result<S::Ok, S::Error>
    where
        S: Serializer,
    {
        ChirpView::from(&self.0).serialize(serializer)
    }
}

fn serialize_chirps<S>(chirps: &[Chirp], serializer: S) -> Result<S::Ok, S::Error>
where
    S: Serializer,
{
    let mut seq = serializer.serialize_seq(Some(chirps.len()))?;
    for chirp in chirps {
        seq.serialize_element(&ChirpView::from(chirp))?;
    }
    seq.end()
}

#[derive(Serialize)]
pub struct PageMeta {
    pub limit: u64,
    pub offset: u64,
}

#[derive(Serialize)]
pub struct ListResponse {
    #[serde(serialize_with = "serialize_chirps")]
    pub results: Vec<Chirp>,
    pub page: PageMeta,
    pub total: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub next_cursor: Option<String>,
}

fn has_cursor_param(raw: Option<&str>) -> bool {
    raw.is_some_and(|q| {
        q.split('&')
            .any(|part| part == "cursor" || part.starts_with("cursor="))
    })
}

pub async fn index(
    RawQuery(raw_query): RawQuery,
    Query(params): Query<ListQuery>,
) -> laravel::Result<Json<ListResponse>> {
    laravel::abort_if(params.size < 1 || params.size > 100, 400)?;

    if has_cursor_param(raw_query.as_deref()) {
        let page = Chirp::query()
            .with(Chirp::author)
            .order_by(Chirp::id.asc())
            .cursor_paginate(params.size)
            .await?;

        let limit = page.per_page();
        let next_cursor = page.next_cursor();
        let results = page.into_items();

        return Ok(Json(ListResponse {
            results,
            page: PageMeta { limit, offset: 0 },
            total: 0,
            next_cursor,
        }));
    }

    let query = Chirp::query().with(Chirp::author);
    let query = match params.order.as_deref() {
        Some("-id") => query.order_by(Chirp::id.desc()),
        None | Some("") | Some("id") => query.order_by(Chirp::id.asc()),
        Some("-created_at") => query
            .order_by(Chirp::created_at.desc())
            .order_by(Chirp::id.desc()),
        Some("created_at") => query
            .order_by(Chirp::created_at.asc())
            .order_by(Chirp::id.asc()),
        Some(_) => return Err(laravel::abort_with(400, "Unknown ordering")),
    };

    let page = query.paginate(params.size).await?;
    let limit = page.per_page();
    let offset = (page.current_page() - 1).saturating_mul(limit);
    let total = page.total();
    let results = page.into_items();

    Ok(Json(ListResponse {
        results,
        page: PageMeta { limit, offset },
        total,
        next_cursor: None,
    }))
}

pub async fn show(Params(id): Params<i64>) -> laravel::Result<Json<ChirpJson>> {
    let chirp = Chirp::query()
        .with(Chirp::author)
        .find_or_fail(id)
        .await?;

    Ok(Json(ChirpJson(chirp)))
}
