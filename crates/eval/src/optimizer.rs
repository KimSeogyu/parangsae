//! Portfolio weight optimizers: Equal Risk Contribution (ERC), Hierarchical
//! Risk Parity (HRP), and non-negative simplex QP.

use crate::error::EvalError;
use crate::matrix::{mat_vec_mul, quad_form, validate_square_finite};

/// Fail-closed wrapper around [`erc_weights`].
pub fn try_erc_weights(cov: &[Vec<f64>], max_iter: usize, tol: f64) -> Result<Vec<f64>, EvalError> {
    validate_square_finite(cov)?;
    if max_iter == 0 || !tol.is_finite() || tol <= 0.0 {
        return Err(EvalError::InvalidConfig);
    }
    Ok(erc_weights(cov, max_iter, tol))
}

/// Fail-closed wrapper around [`hrp_weights`].
pub fn try_hrp_weights(cov: &[Vec<f64>]) -> Result<Vec<f64>, EvalError> {
    validate_square_finite(cov)?;
    Ok(hrp_weights(cov))
}

/// Fail-closed wrapper around [`non_negative_qp`].
pub fn try_non_negative_qp(
    cov: &[Vec<f64>],
    mu: &[f64],
    mu_weight: f64,
    max_iter: usize,
) -> Result<Vec<f64>, EvalError> {
    validate_square_finite(cov)?;
    if mu.len() != cov.len() {
        return Err(EvalError::DimensionMismatch);
    }
    if mu.iter().any(|v| !v.is_finite()) || !mu_weight.is_finite() {
        return Err(EvalError::NonFiniteInput);
    }
    if max_iter == 0 {
        return Err(EvalError::InvalidConfig);
    }
    Ok(non_negative_qp(cov, mu, mu_weight, max_iter))
}

/// Equal Risk Contribution (risk-parity) weights via multiplicative fixed-point iteration.
pub fn erc_weights(cov: &[Vec<f64>], max_iter: usize, tol: f64) -> Vec<f64> {
    let n = cov.len();
    if n == 0 || cov.iter().any(|r| r.len() != n) {
        return Vec::new();
    }
    let mut w = vec![1.0 / (n as f64); n];
    for _ in 0..max_iter {
        let mrc = mat_vec_mul(cov, &w);
        let port_var = quad_form(cov, &w);
        if port_var <= 0.0 || !port_var.is_finite() {
            return vec![1.0 / (n as f64); n];
        }
        let target_rc = port_var / (n as f64);
        let mut max_err = 0.0f64;
        let mut next = vec![0.0; n];
        for i in 0..n {
            let rc = w[i] * mrc[i];
            max_err = max_err.max((rc / port_var - 1.0 / (n as f64)).abs());
            next[i] = (w[i] * (target_rc / rc.max(1e-18)).sqrt()).max(1e-12);
        }
        let sum: f64 = next.iter().sum();
        for v in &mut next {
            *v /= sum;
        }
        w = next;
        if max_err < tol {
            break;
        }
    }
    w
}

/// Projects vector `v` onto the probability simplex `{w >= 0, sum(w) = 1}`.
fn project_simplex(v: &[f64]) -> Vec<f64> {
    let n = v.len();
    if n == 0 {
        return Vec::new();
    }
    let mut u = v.to_vec();
    u.sort_by(|a, b| b.total_cmp(a));
    let mut cssv = 0.0;
    let mut rho = 0usize;
    for (i, &val) in u.iter().enumerate() {
        cssv += val;
        if val - (cssv - 1.0) / ((i + 1) as f64) > 0.0 {
            rho = i;
        }
    }
    let sum_top: f64 = u[..=rho].iter().sum();
    let theta = (sum_top - 1.0) / ((rho + 1) as f64);
    v.iter().map(|&x| (x - theta).max(0.0)).collect()
}

/// Hierarchical Risk Parity (Lopez de Prado): correlation-distance ordering
/// followed by recursive inverse-variance bisection.
pub fn hrp_weights(cov: &[Vec<f64>]) -> Vec<f64> {
    let n = cov.len();
    if n == 0 || cov.iter().any(|r| r.len() != n) {
        return Vec::new();
    }
    if n == 1 {
        return vec![1.0];
    }
    // Compute distance matrix d_ij = sqrt(0.5 * (1 - corr_ij)).
    let stds: Vec<f64> = (0..n).map(|i| cov[i][i].max(1e-15).sqrt()).collect();
    let mut dist = vec![vec![0.0; n]; n];
    for i in 0..n {
        for j in 0..n {
            let corr = (cov[i][j] / (stds[i] * stds[j])).clamp(-1.0, 1.0);
            dist[i][j] = (0.5 * (1.0 - corr)).max(0.0).sqrt();
        }
    }
    enum HrpNode {
        Leaf(usize),
        Branch {
            left: Box<HrpNode>,
            right: Box<HrpNode>,
            leaves: Vec<usize>,
        },
    }

    impl HrpNode {
        fn leaves_slice(&self, buf: &mut Vec<usize>) {
            match self {
                Self::Leaf(i) => buf.push(*i),
                Self::Branch { leaves, .. } => buf.extend_from_slice(leaves),
            }
        }
    }

    // Single-linkage agglomerative binary clustering on correlation distance.
    let mut nodes: Vec<HrpNode> = (0..n).map(HrpNode::Leaf).collect();
    let mut left_leaves = Vec::new();
    let mut right_leaves = Vec::new();
    while nodes.len() > 1 {
        let mut best_pair = (0usize, 1usize);
        let mut best_dist = f64::INFINITY;
        for a in 0..nodes.len() {
            left_leaves.clear();
            nodes[a].leaves_slice(&mut left_leaves);
            for (b, node_b) in nodes.iter().enumerate().skip(a + 1) {
                right_leaves.clear();
                node_b.leaves_slice(&mut right_leaves);
                let mut d_min = f64::INFINITY;
                for &i in &left_leaves {
                    for &j in &right_leaves {
                        if dist[i][j] < d_min {
                            d_min = dist[i][j];
                        }
                    }
                }
                if d_min < best_dist {
                    best_dist = d_min;
                    best_pair = (a, b);
                }
            }
        }
        let right = nodes.remove(best_pair.1);
        let left = nodes.remove(best_pair.0);
        let mut merged = Vec::new();
        left.leaves_slice(&mut merged);
        right.leaves_slice(&mut merged);
        nodes.push(HrpNode::Branch {
            left: Box::new(left),
            right: Box::new(right),
            leaves: merged,
        });
    }

    let cluster_var = |items: &[usize]| -> f64 {
        let inv_diag: Vec<f64> = items.iter().map(|&i| 1.0 / cov[i][i].max(1e-15)).collect();
        let s: f64 = inv_diag.iter().sum();
        let ws: Vec<f64> = inv_diag.iter().map(|&v| v / s).collect();
        let mut v = 0.0;
        for (a, &i) in items.iter().enumerate() {
            for (b, &j) in items.iter().enumerate() {
                v += ws[a] * cov[i][j] * ws[b];
            }
        }
        v.max(1e-15)
    };

    let mut weights = vec![1.0; n];
    if let Some(root) = nodes.pop() {
        let mut stack = vec![root];
        let mut lbuf = Vec::new();
        let mut rbuf = Vec::new();
        while let Some(node) = stack.pop() {
            if let HrpNode::Branch { left, right, .. } = node {
                lbuf.clear();
                rbuf.clear();
                left.leaves_slice(&mut lbuf);
                right.leaves_slice(&mut rbuf);
                let vl = cluster_var(&lbuf);
                let vr = cluster_var(&rbuf);
                let alpha = 1.0 - vl / (vl + vr);
                for &i in &lbuf {
                    weights[i] *= alpha;
                }
                for &i in &rbuf {
                    weights[i] *= 1.0 - alpha;
                }
                stack.push(*left);
                stack.push(*right);
            }
        }
    }
    let sum: f64 = weights.iter().sum();
    if sum > 0.0 {
        for v in &mut weights {
            *v /= sum;
        }
    }
    weights
}

/// Solves `min 0.5 * w' Sigma w - risk_aversion_inv * mu' w` subject to
/// `w >= 0, sum(w) = 1` via projected gradient descent.
pub fn non_negative_qp(cov: &[Vec<f64>], mu: &[f64], mu_weight: f64, max_iter: usize) -> Vec<f64> {
    let n = cov.len();
    if n == 0 || mu.len() != n || cov.iter().any(|r| r.len() != n) {
        return Vec::new();
    }
    let mut w = vec![1.0 / (n as f64); n];
    // Estimate Lipschitz constant via Frobenius norm upper bound.
    let frob_sq: f64 = cov.iter().flatten().map(|v| v * v).sum();
    let lip = frob_sq.sqrt().max(1e-8);
    let step = 0.5 / lip;

    for _ in 0..max_iter {
        let mut cand = vec![0.0; n];
        for i in 0..n {
            let mut grad = -mu_weight * mu[i];
            for j in 0..n {
                grad += cov[i][j] * w[j];
            }
            cand[i] = w[i] - step * grad;
        }
        let next = project_simplex(&cand);
        let diff: f64 = next.iter().zip(&w).map(|(a, b)| (a - b).abs()).sum();
        w = next;
        if diff < 1e-10 {
            break;
        }
    }
    w
}
