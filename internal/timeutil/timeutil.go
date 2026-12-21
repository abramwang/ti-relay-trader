package timeutil

import "time"

const LocationName = "Asia/Shanghai"

var businessLocation = loadBusinessLocation()

func loadBusinessLocation() *time.Location {
	location, err := time.LoadLocation(LocationName)
	if err != nil {
		return time.FixedZone(LocationName, 8*60*60)
	}
	return location
}

func Location() *time.Location {
	return businessLocation
}

func Now() time.Time {
	return time.Now().In(businessLocation)
}

// AShareTradingDayClose takes a confirmed trading day, not a wall-clock date
// inferred for a continuously available simulation counter.
func AShareTradingDayClose(day string) time.Time {
	midnight, err := time.ParseInLocation(time.DateOnly, day, businessLocation)
	if err != nil {
		return time.Time{}
	}
	return midnight.Add(15 * time.Hour)
}

func InBusinessLocation(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.In(businessLocation)
}

func FormatRFC3339Nano(t time.Time) string {
	return InBusinessLocation(t).Format(time.RFC3339Nano)
}
