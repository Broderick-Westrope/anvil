//! Wall-clock times as the user's clock reads them: `HH:MM`, `27 Dec`, `Sun 27 Dec`, and the
//! local midnight a day starts from. Every Unix ms time the GUI shows or counts days from goes
//! through here.

use rune::time::LocalTime;

const MONTHS: [&str; 12] = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const DAYS: [&str; 7] = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const DAY_MS: i64 = 86_400_000;

/// A Unix ms time as local `HH:MM`.
pub fn clock(ms: i64) -> String {
    let at = LocalTime::at(ms);
    format!("{:02}:{:02}", at.hour, at.minute)
}

/// A Unix ms time's local day and month: `27 Dec`.
pub fn day_month(ms: i64) -> String {
    day_month_of(LocalTime::at(ms))
}

/// A Unix ms time's local weekday, day and month: `Sun 27 Dec`.
pub fn weekday_day_month(ms: i64) -> String {
    weekday_day_month_at(ms, LocalTime::at(ms).offset)
}

/// Local midnight before `now`, Unix ms: when the local day holding `now` began. On a day the
/// clocks change, that midnight had a different offset from `now`'s, so it is not `now` less
/// the time shown.
pub fn midnight(now: i64) -> i64 {
    midnight_in(now, |ms| LocalTime::at(ms).offset)
}

fn day_month_of(at: LocalTime) -> String {
    format!("{} {}", at.day, MONTHS[(at.month as usize).saturating_sub(1).min(11)])
}

fn weekday_day_month_at(ms: i64, offset: i32) -> String {
    let local_days = (ms + i64::from(offset) * 1000).div_euclid(DAY_MS);
    let weekday = DAYS[(local_days + 4).rem_euclid(7) as usize];
    format!("{weekday} {}", day_month_of(LocalTime::at_offset(ms, offset)))
}

/// `midnight` in a time zone whose offset, seconds east of UTC, at a Unix ms time is
/// `offset_at`.
fn midnight_in(now: i64, offset_at: impl Fn(i64) -> i32) -> i64 {
    let offset = offset_at(now);
    let at = LocalTime::at_offset(now, offset);
    let shown = i64::from(at.hour * 3600 + at.minute * 60 + at.second) * 1000 + now.rem_euclid(1000);
    let at_nows_offset = now - shown;
    at_nows_offset + i64::from(offset - offset_at(at_nows_offset)) * 1000
}

#[cfg(test)]
mod tests {
    use super::*;

    const HOUR: i64 = 3_600_000;
    const AEST: i32 = 10 * 3600;
    const AEDT: i32 = 11 * 3600;
    /// 5 Apr 2026, 03:00 AEDT, when Sydney's clocks went back to 02:00 AEST.
    const DST_ENDS: i64 = 1_775_318_400_000;
    /// 4 Oct 2026, 02:00 AEST, when Sydney's clocks went forward to 03:00 AEDT.
    const DST_STARTS: i64 = 1_791_043_200_000;

    fn sydney_2026(ms: i64) -> i32 {
        if (DST_ENDS..DST_STARTS).contains(&ms) { AEST } else { AEDT }
    }

    #[test]
    fn midnight_is_when_the_day_began_on_the_days_the_clocks_change() {
        let ended_at_3pm = 1_775_365_200_000;
        assert_eq!(LocalTime::at_offset(ended_at_3pm, AEST).hour, 15);
        let ended_midnight = 1_775_307_600_000;
        assert_eq!(LocalTime::at_offset(ended_midnight, AEDT).hour, 0);
        assert_eq!(midnight_in(ended_at_3pm, sydney_2026), ended_midnight, "25 hours before 15:00 on 5 Apr");

        let started_at_3pm = 1_791_086_400_000;
        assert_eq!(LocalTime::at_offset(started_at_3pm, AEDT).hour, 15);
        let started_midnight = 1_791_036_000_000;
        assert_eq!(LocalTime::at_offset(started_midnight, AEST).hour, 0);
        assert_eq!(midnight_in(started_at_3pm, sydney_2026), started_midnight, "14 hours before 15:00 on 4 Oct");

        assert_eq!(midnight_in(DST_ENDS - 1, sydney_2026), ended_midnight, "before the change");
        assert_eq!(midnight_in(DST_STARTS, sydney_2026), started_midnight, "the change itself");
    }

    #[test]
    fn midnight_on_an_ordinary_day_is_now_less_the_time_shown() {
        let now = DST_ENDS + 20 * 24 * HOUR + 9 * HOUR + 123;
        let at = LocalTime::at_offset(now, AEST);
        let expected = now - i64::from(at.hour * 3600 + at.minute * 60 + at.second) * 1000 - 123;
        assert_eq!(midnight_in(now, sydney_2026), expected);
        assert_eq!(midnight_in(expected, sydney_2026), expected, "midnight is its own day's start");
        assert_eq!(midnight_in(expected - 1, sydney_2026), expected - 24 * HOUR);
    }

    #[test]
    fn midnight_in_the_os_time_zone_is_at_most_a_day_before_now() {
        let now = crate::fixture::NOW;
        assert!(midnight(now) <= now && now - midnight(now) < 25 * HOUR);
        assert_eq!(LocalTime::at(midnight(now)).hour, 0);
    }

    #[test]
    fn dates_read_as_the_mock_writes_them() {
        assert_eq!(day_month_of(LocalTime::at_offset(DST_STARTS, AEST)), "4 Oct");
        assert_eq!(weekday_day_month_at(DST_STARTS, AEST), "Sun 4 Oct");
        assert_eq!(weekday_day_month_at(DST_STARTS, 0), "Sat 3 Oct", "16:00 UTC the day before");
        assert_eq!(weekday_day_month_at(0, 0), "Thu 1 Jan");
    }
}
