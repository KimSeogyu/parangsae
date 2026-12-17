#[path = "paper_core.rs"]
mod core;

pub use core::*;

use parangsae_execution::{
    HaltCause, PaperAction, PaperCommand, PaperReport, PaperSession, PaperTerminal,
};
pub fn partial() -> (PaperSession, Vec<PaperCommand>) {
    let mut commands = prefix();
    let first = fill(4, 1, 100_000);
    let second = fill(5, 2, 300_000);
    commands.extend([
        deliver(4, &first),
        deliver(5, &second),
        deliver(6, &first),
        cut(7, PaperTerminal::Filled, vec![first, second]),
        command(8, PaperAction::ReconcilePortfolio),
    ]);
    (session(), commands)
}
pub fn cancel_race() -> (PaperSession, Vec<PaperCommand>) {
    let mut commands = prefix();
    let first = fill(4, 1, 100_000);
    let race = fill(7, 2, 100_000);
    commands.extend([
        deliver(4, &first),
        command(
            5,
            PaperAction::Cancel {
                client_order_id: id(1),
            },
        ),
        command(
            6,
            PaperAction::Deliver(observation(
                PaperReport::CancelConfirmed {
                    client_order_id: id(1),
                },
                6,
            )),
        ),
        deliver(7, &race),
        cut(8, PaperTerminal::Canceled, vec![first, race]),
        command(9, PaperAction::ReconcilePortfolio),
    ]);
    (session(), commands)
}
pub fn unknown() -> (PaperSession, Vec<PaperCommand>) {
    let mut commands = prefix();
    commands.extend([
        command(
            4,
            PaperAction::Timeout {
                client_order_id: id(1),
            },
        ),
        cut(10, PaperTerminal::Filled, vec![fill(5, 1, 400_000)]),
        command(11, PaperAction::ReconcilePortfolio),
        command(12, PaperAction::Resume { expected_epoch: 1 }),
    ]);
    (session(), commands)
}
pub fn halted() -> (PaperSession, Vec<PaperCommand>) {
    (
        session(),
        vec![
            plan(1, 1),
            command(2, PaperAction::Halt(HaltCause::RiskTrip)),
            command(
                3,
                PaperAction::Dispatch {
                    client_order_id: id(1),
                },
            ),
            command(4, PaperAction::ReconcilePortfolio),
            command(5, PaperAction::Resume { expected_epoch: 1 }),
        ],
    )
}

pub fn cancel_denied_unknown() -> (PaperSession, Vec<PaperCommand>) {
    let mut commands: Vec<_> = prefix().into_iter().take(2).collect();
    commands.extend([
        command(
            3,
            PaperAction::Cancel {
                client_order_id: id(1),
            },
        ),
        command(
            4,
            PaperAction::Deliver(observation(
                PaperReport::CancelDenied {
                    client_order_id: id(1),
                },
                4,
            )),
        ),
        cut(8, PaperTerminal::Filled, vec![fill(5, 1, 400_000)]),
        command(9, PaperAction::ReconcilePortfolio),
        command(10, PaperAction::Resume { expected_epoch: 1 }),
    ]);
    (session(), commands)
}
