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

/// A Unix ms time as local `HH:MM`, its day and month first when it isn't on `now`'s local
/// day: `27 Dec 14:02`.
pub fn clock_on(ms: i64, now: i64) -> String {
    if midnight(ms) >= midnight(now) { clock(ms) } else { format!("{} {}", day_month(ms), clock(ms)) }
}

/// A Unix ms time's local day and month: `27 Dec`.
pub fn day_month(ms: i64) -> String {
    day_month_in(LocalTime::at(ms))
}

/// A Unix ms time's local weekday, day and month: `Sun 27 Dec`.
pub fn weekday_day_month(ms: i64) -> String {
    weekday_day_month_at(ms, LocalTime::at(ms).offset)
}

/// Local midnight before `now`, Unix ms: the first instant of the local day holding `now`. On a
/// day the clocks change that is not `now` less the time shown: midnight may have had another
/// offset, may not exist (the day starts at 01:00), or may happen twice (the first counts).
pub fn midnight(now: i64) -> i64 {
    midnight_in(now, |ms| LocalTime::at(ms).offset)
}

fn day_month_in(at: LocalTime) -> String {
    format!("{} {}", at.day, MONTHS[(at.month as usize).saturating_sub(1).min(11)])
}

fn weekday_day_month_at(ms: i64, offset: i32) -> String {
    let local_days = (ms + i64::from(offset) * 1000).div_euclid(DAY_MS);
    let weekday = DAYS[(local_days + 4).rem_euclid(7) as usize];
    format!("{weekday} {}", day_month_in(LocalTime::at_offset(ms, offset)))
}

/// `midnight` in a time zone whose offset, seconds east of UTC, at a Unix ms time is
/// `offset_at`.
fn midnight_in(now: i64, offset_at: impl Fn(i64) -> i32) -> i64 {
    let offset = offset_at(now);
    let today = LocalTime::at_offset(now, offset);
    let shown = i64::from(today.hour * 3600 + today.minute * 60 + today.second) * 1000 + now.rem_euclid(1000);
    let naive = now - shown;
    let start = naive + i64::from(offset - offset_at(naive)) * 1000;
    let fell_back = i64::from(offset_at(start - 1) - offset_at(start)) * 1000;
    if fell_back > 0 {
        let first = start - fell_back;
        let then = LocalTime::at_offset(first, offset_at(first));
        if (then.year, then.month, then.day, then.hour, then.minute) == (today.year, today.month, today.day, 0, 0) {
            return first;
        }
    }
    start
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
        assert_eq!(midnight_in(ended_at_3pm, sydney_2026), ended_midnight, "16 hours before 15:00 on 5 Apr");

        let started_at_3pm = 1_791_086_400_000;
        assert_eq!(LocalTime::at_offset(started_at_3pm, AEDT).hour, 15);
        let started_midnight = 1_791_036_000_000;
        assert_eq!(LocalTime::at_offset(started_midnight, AEST).hour, 0);
        assert_eq!(midnight_in(started_at_3pm, sydney_2026), started_midnight, "14 hours before 15:00 on 4 Oct");

        assert_eq!(midnight_in(DST_ENDS - 1, sydney_2026), ended_midnight, "before the change");
        assert_eq!(midnight_in(DST_ENDS, sydney_2026), ended_midnight, "the change itself");
        assert_eq!(midnight_in(DST_ENDS + HOUR / 2, sydney_2026), ended_midnight, "the repeated hour");
        assert_eq!(midnight_in(DST_STARTS - 1, sydney_2026), started_midnight, "before the change");
        assert_eq!(midnight_in(DST_STARTS, sydney_2026), started_midnight, "the change itself");
    }

    #[test]
    fn a_day_whose_midnight_never_happened_starts_at_one() {
        let (before, after) = (-3 * 3600, -2 * 3600);
        let sprang = 1_508_036_400_000;
        let sao_paulo_2017 = |ms: i64| if ms < sprang { before } else { after };
        assert_eq!(LocalTime::at_offset(sprang, after).hour, 1);
        assert_eq!(midnight_in(1_508_079_600_000, sao_paulo_2017), sprang, "13:00 on 15 Oct 2017");
        assert_eq!(midnight_in(sprang - 1, sao_paulo_2017), sprang - 24 * HOUR, "23:59:59 the day before");
    }

    #[test]
    fn a_day_whose_midnight_happened_twice_starts_at_the_first() {
        let (summer, winter) = (-4 * 3600, -5 * 3600);
        let fell = 1_478_408_400_000;
        let havana_2016 = |ms: i64| if ms < fell { summer } else { winter };
        let first = 1_478_404_800_000;
        assert_eq!(LocalTime::at_offset(first, summer).hour, 0);
        assert_eq!(LocalTime::at_offset(fell, winter).hour, 0);
        assert_eq!(midnight_in(fell + 12 * HOUR, havana_2016), first, "noon on 6 Nov 2016");
        assert_eq!(midnight_in(fell, havana_2016), first, "the second midnight");
        assert_eq!(midnight_in(first + HOUR / 2, havana_2016), first, "between the two");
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
    fn midnight_in_the_os_time_zone_is_at_most_a_long_day_before_now() {
        let now = crate::fixture::NOW;
        assert!(midnight(now) <= now && now - midnight(now) < 25 * HOUR);
        assert_eq!(LocalTime::at(midnight(now)).hour, 0);
    }

    #[test]
    fn dates_read_as_the_mock_writes_them() {
        assert_eq!(day_month_in(LocalTime::at_offset(DST_STARTS, AEST)), "4 Oct");
        assert_eq!(weekday_day_month_at(DST_STARTS, AEST), "Sun 4 Oct");
        assert_eq!(weekday_day_month_at(DST_STARTS, 0), "Sat 3 Oct", "16:00 UTC the day before");
        assert_eq!(weekday_day_month_at(0, 0), "Thu 1 Jan");
    }
}
