//! Shared dense linear algebra primitives for regression and portfolio optimization.

/// Inverts a square matrix via Gauss-Jordan elimination with partial pivoting.
pub(crate) fn invert_matrix(mat: &[Vec<f64>]) -> Option<Vec<Vec<f64>>> {
    let p = mat.len();
    if p == 0 || mat.iter().any(|r| r.len() != p) {
        return None;
    }
    let mut aug = vec![vec![0.0; 2 * p]; p];
    for i in 0..p {
        for j in 0..p {
            let v = mat[i][j];
            if !v.is_finite() {
                return None;
            }
            aug[i][j] = v;
        }
        aug[i][p + i] = 1.0;
    }
    for col in 0..p {
        let mut pivot_row = col;
        let mut best = aug[col][col].abs();
        for (r, row) in aug.iter().enumerate().skip(col + 1) {
            if row[col].abs() > best {
                best = row[col].abs();
                pivot_row = r;
            }
        }
        if best < 1e-12 {
            return None;
        }
        aug.swap(col, pivot_row);
        let div = aug[col][col];
        for v in &mut aug[col] {
            *v /= div;
        }
        let pivot = aug[col].clone();
        for (r, row) in aug.iter_mut().enumerate() {
            if r == col {
                continue;
            }
            let factor = row[col];
            if factor != 0.0 {
                for (c, cell) in row.iter_mut().enumerate() {
                    *cell -= factor * pivot[c];
                }
            }
        }
    }
    Some(aug.into_iter().map(|r| r[p..].to_vec()).collect())
}

/// Computes `y = mat * vec`.
pub(crate) fn mat_vec_mul(mat: &[Vec<f64>], vec: &[f64]) -> Vec<f64> {
    mat.iter()
        .map(|row| row.iter().zip(vec).map(|(a, b)| a * b).sum())
        .collect()
}

/// Computes quadratic form `w' * mat * w`.
pub(crate) fn quad_form(mat: &[Vec<f64>], w: &[f64]) -> f64 {
    let mv = mat_vec_mul(mat, w);
    w.iter().zip(&mv).map(|(a, b)| a * b).sum()
}

/// Validates a non-empty square matrix with finite entries.
pub(crate) fn validate_square_finite(mat: &[Vec<f64>]) -> Result<(), crate::error::EvalError> {
    let n = mat.len();
    if n == 0 || mat.iter().any(|r| r.len() != n) {
        return Err(crate::error::EvalError::DimensionMismatch);
    }
    if mat.iter().flatten().any(|v| !v.is_finite()) {
        return Err(crate::error::EvalError::NonFiniteInput);
    }
    Ok(())
}
