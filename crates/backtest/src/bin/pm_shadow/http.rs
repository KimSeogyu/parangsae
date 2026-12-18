use std::fmt;
use std::time::Duration;

use parangsae_execution::papi::{OpsAlert, PapiCredentials, PapiMethod, PapiSignedRequest};
use reqwest::blocking::Client;

#[derive(Clone)]
pub struct SecretString(String);

impl SecretString {
    pub fn new(value: String) -> Self {
        Self(value)
    }

    pub fn expose(&self) -> &str {
        &self.0
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
}

impl fmt::Debug for SecretString {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("[redacted]")
    }
}

#[derive(Debug)]
pub struct EnvCredentials {
    api_key: SecretString,
    api_secret: SecretString,
}

impl EnvCredentials {
    pub fn load_required() -> Result<Self, String> {
        let key = std::env::var("BINANCE_PAPI_API_KEY")
            .map_err(|_| "missing BINANCE_PAPI_API_KEY environment variable".to_owned())?;
        let secret = std::env::var("BINANCE_PAPI_API_SECRET")
            .map_err(|_| "missing BINANCE_PAPI_API_SECRET environment variable".to_owned())?;
        let creds = Self {
            api_key: SecretString::new(key),
            api_secret: SecretString::new(secret),
        };
        let _ = creds.as_papi()?;
        Ok(creds)
    }

    pub fn load_optional() -> Result<Option<Self>, String> {
        let key = std::env::var("BINANCE_PAPI_API_KEY").ok();
        let secret = std::env::var("BINANCE_PAPI_API_SECRET").ok();
        match (key, secret) {
            (None, None) => Ok(None),
            (Some(k), Some(s)) if k.is_empty() && s.is_empty() => Ok(None),
            (Some(k), Some(s)) => {
                let creds = Self {
                    api_key: SecretString::new(k),
                    api_secret: SecretString::new(s),
                };
                let _ = creds.as_papi()?;
                Ok(Some(creds))
            }
            _ => Err(
                "BINANCE_PAPI_API_KEY and BINANCE_PAPI_API_SECRET must both be set or both unset"
                    .to_owned(),
            ),
        }
    }

    pub fn as_papi(&self) -> Result<PapiCredentials<'_>, String> {
        PapiCredentials::from_str_pair(self.api_key.expose(), self.api_secret.expose())
            .map_err(|_| "invalid BINANCE_PAPI_API_KEY or BINANCE_PAPI_API_SECRET".to_owned())
    }
}

#[derive(Debug)]
pub struct AlertTargets {
    telegram_api_base: String,
    telegram_bot_token: Option<SecretString>,
    telegram_chat_id: Option<String>,
    slack_webhook_url: Option<SecretString>,
}

impl AlertTargets {
    pub fn from_env(telegram_api_base: String) -> Self {
        let telegram_bot_token = std::env::var("TELEGRAM_BOT_TOKEN")
            .ok()
            .filter(|v| !v.is_empty())
            .map(SecretString::new);
        let telegram_chat_id = std::env::var("TELEGRAM_CHAT_ID")
            .ok()
            .filter(|v| !v.is_empty());
        let slack_webhook_url = std::env::var("SLACK_WEBHOOK_URL")
            .ok()
            .filter(|v| !v.is_empty())
            .map(SecretString::new);
        Self {
            telegram_api_base,
            telegram_bot_token,
            telegram_chat_id,
            slack_webhook_url,
        }
    }

    pub fn deliver(&self, client: &Client, alert: &OpsAlert) -> Vec<String> {
        let mut errors = Vec::new();
        if let (Some(token), Some(chat_id)) = (&self.telegram_bot_token, &self.telegram_chat_id) {
            if !token.is_empty() {
                match alert.to_telegram_json(chat_id) {
                    Ok(body) => {
                        let url = format!(
                            "{}/bot{}/sendMessage",
                            self.telegram_api_base,
                            token.expose()
                        );
                        match client
                            .post(&url)
                            .header("Content-Type", "application/json")
                            .body(body)
                            .send()
                        {
                            Ok(resp) if resp.status().is_success() => {}
                            Ok(resp) => {
                                errors.push(format!(
                                    "telegram sendMessage returned HTTP {}",
                                    resp.status().as_u16()
                                ));
                            }
                            Err(err) => {
                                errors.push(format!(
                                    "telegram sendMessage failed: {}",
                                    err.without_url()
                                ));
                            }
                        }
                    }
                    Err(err) => errors.push(format!("telegram payload error: {err}")),
                }
            }
        }
        if let Some(webhook) = &self.slack_webhook_url {
            if !webhook.is_empty() {
                match alert.to_slack_json() {
                    Ok(body) => {
                        match client
                            .post(webhook.expose())
                            .header("Content-Type", "application/json")
                            .body(body)
                            .send()
                        {
                            Ok(resp) if resp.status().is_success() => {}
                            Ok(resp) => {
                                errors.push(format!(
                                    "slack webhook returned HTTP {}",
                                    resp.status().as_u16()
                                ));
                            }
                            Err(err) => {
                                errors.push(format!("slack webhook failed: {}", err.without_url()));
                            }
                        }
                    }
                    Err(err) => errors.push(format!("slack payload error: {err}")),
                }
            }
        }
        errors
    }
}

#[derive(Debug)]
pub enum BinanceHttpError {
    Restricted451 {
        path: String,
    },
    HttpStatus {
        method: &'static str,
        path: String,
        status: u16,
    },
    Transport {
        method: &'static str,
        path: String,
        detail: String,
    },
    MethodDisallowed {
        path: &'static str,
    },
}

impl fmt::Display for BinanceHttpError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Restricted451 { path } => {
                write!(f, "BLOCKED HTTP 451 restricted jurisdiction on {path}")
            }
            Self::HttpStatus {
                method,
                path,
                status,
            } => write!(f, "{method} {path} -> HTTP {status}"),
            Self::Transport {
                method,
                path,
                detail,
            } => write!(f, "{method} {path}: {detail}"),
            Self::MethodDisallowed { path } => {
                write!(f, "disallowed HTTP method for {path}")
            }
        }
    }
}

pub struct BinanceHttpClient {
    client: Client,
    requests_total: u64,
    http_451_count: u64,
}

impl BinanceHttpClient {
    pub fn new() -> Result<Self, String> {
        let client = Client::builder()
            .timeout(Duration::from_secs(8))
            .user_agent("parangsae-pm-shadow/0.1")
            .build()
            .map_err(|err| format!("http client init failed: {}", err.without_url()))?;
        Ok(Self {
            client,
            requests_total: 0,
            http_451_count: 0,
        })
    }

    pub const fn raw_client(&self) -> &Client {
        &self.client
    }

    pub const fn requests_total(&self) -> u64 {
        self.requests_total
    }

    pub const fn http_451_count(&self) -> u64 {
        self.http_451_count
    }

    pub fn get_public(
        &mut self,
        base_url: &str,
        path_and_query: &str,
    ) -> Result<String, BinanceHttpError> {
        self.requests_total = self.requests_total.saturating_add(1);
        let url = format!("{base_url}{path_and_query}");
        let label = path_and_query
            .split('?')
            .next()
            .unwrap_or(path_and_query)
            .to_owned();
        let resp = self
            .client
            .get(&url)
            .send()
            .map_err(|err| BinanceHttpError::Transport {
                method: "GET",
                path: label.clone(),
                detail: err.without_url().to_string(),
            })?;
        self.read_response("GET", label, resp)
    }

    pub fn send_signed_get(
        &mut self,
        base_url: &str,
        req: &PapiSignedRequest,
    ) -> Result<String, BinanceHttpError> {
        if req.method() != PapiMethod::Get {
            return Err(BinanceHttpError::MethodDisallowed { path: req.path() });
        }
        self.requests_total = self.requests_total.saturating_add(1);
        let url = format!("{base_url}{}?{}", req.path(), req.query_with_signature());
        let (header_name, header_val) = req.api_key_header();
        let resp = self
            .client
            .get(&url)
            .header(header_name, header_val)
            .send()
            .map_err(|err| BinanceHttpError::Transport {
                method: "GET",
                path: req.path().to_owned(),
                detail: err.without_url().to_string(),
            })?;
        self.read_response("GET", req.path().to_owned(), resp)
    }

    pub fn send_signed_delete(
        &mut self,
        base_url: &str,
        req: &PapiSignedRequest,
    ) -> Result<u16, BinanceHttpError> {
        if req.method() != PapiMethod::Delete {
            return Err(BinanceHttpError::MethodDisallowed { path: req.path() });
        }
        self.requests_total = self.requests_total.saturating_add(1);
        let url = format!("{base_url}{}?{}", req.path(), req.query_with_signature());
        let (header_name, header_val) = req.api_key_header();
        let resp = self
            .client
            .delete(&url)
            .header(header_name, header_val)
            .send()
            .map_err(|err| BinanceHttpError::Transport {
                method: "DELETE",
                path: req.path().to_owned(),
                detail: err.without_url().to_string(),
            })?;
        let status = resp.status().as_u16();
        if status == 451 {
            self.http_451_count = self.http_451_count.saturating_add(1);
            return Err(BinanceHttpError::Restricted451 {
                path: req.path().to_owned(),
            });
        }
        Ok(status)
    }

    fn read_response(
        &mut self,
        method: &'static str,
        path: String,
        resp: reqwest::blocking::Response,
    ) -> Result<String, BinanceHttpError> {
        let status = resp.status();
        if status.as_u16() == 451 {
            self.http_451_count = self.http_451_count.saturating_add(1);
            return Err(BinanceHttpError::Restricted451 { path });
        }
        if !status.is_success() {
            return Err(BinanceHttpError::HttpStatus {
                method,
                path,
                status: status.as_u16(),
            });
        }
        resp.text().map_err(|err| BinanceHttpError::Transport {
            method,
            path,
            detail: err.without_url().to_string(),
        })
    }
}
