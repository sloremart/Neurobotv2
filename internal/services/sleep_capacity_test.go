package services

import (
	"fmt"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// sleepOn son n citas de sueño esa noche, las primeras cpap de titulación de CPAP, con ids «<día>-<i>».
func sleepOn(day string, n, cpap int) []domain.SleepBooking {
	date, _ := time.Parse("2006-01-02", day)
	var out []domain.SleepBooking
	for i := range n {
		out = append(out, domain.SleepBooking{AppointmentID: fmt.Sprintf("%s-%d", day, i), Date: date, CPAP: i < cpap})
	}
	return out
}

// videoAt es un video de esas horas que empieza en «YYYY-MM-DD HH:MM».
func videoAt(start string, hours int) domain.VideoBooking {
	at, _ := time.Parse("2006-01-02 15:04", start)
	return domain.VideoBooking{AppointmentID: "v-" + start, Date: civilDay(at), Start: at, Hours: hours}
}

func TestSleepPlacesFree(t *testing.T) {
	const night, yesterday = "2027-03-04", "2027-03-03"
	noClock := videoAt(night+" 05:30", 12)
	noClock.Start = time.Time{}
	for name, c := range map[string]struct {
		sleep      []domain.SleepBooking
		videos     []domain.VideoBooking
		exclude    string
		beds, cpap int
	}{
		"vacía":                        {beds: 8, cpap: 2},
		"seis con los dos CPAP":        {sleep: sleepOn(night, 6, 2), beds: 2},
		"siete sin CPAP":               {sleep: sleepOn(night, 7, 0), beds: 1, cpap: 1},
		"nueve":                        {sleep: sleepOn(night, 9, 0)},
		"tres CPAP":                    {sleep: sleepOn(night, 3, 3), beds: 5},
		"las de otra noche no cuentan": {sleep: sleepOn(yesterday, 8, 2), beds: 8, cpap: 2},
		"siete y un video de 48 h":     {sleep: sleepOn(night, 7, 0), videos: []domain.VideoBooking{videoAt(yesterday+" 05:30", 48)}},
		"24 h de esa mañana":           {videos: []domain.VideoBooking{videoAt(night+" 05:30", 24)}, beds: 7, cpap: 2},
		"24 h de ayer en la mañana":    {videos: []domain.VideoBooking{videoAt(yesterday+" 05:30", 24)}, beds: 8, cpap: 2},
		"24 h de ayer a las 17:00":     {videos: []domain.VideoBooking{videoAt(yesterday+" 17:00", 24)}, beds: 8, cpap: 2},
		"12 h a las 17:00":             {videos: []domain.VideoBooking{videoAt(night+" 17:00", 12)}, beds: 7, cpap: 2},
		"12 h a las 5:30":              {videos: []domain.VideoBooking{videoAt(night+" 05:30", 12)}, beds: 8, cpap: 2},
		"12 h de ayer a las 17:00":     {videos: []domain.VideoBooking{videoAt(yesterday+" 17:00", 12)}, beds: 8, cpap: 2},
		"72 h, tercera noche":          {videos: []domain.VideoBooking{videoAt("2027-03-02 05:30", 72)}, beds: 7, cpap: 2},
		"72 h, primera noche":          {videos: []domain.VideoBooking{videoAt(night+" 05:30", 72)}, beds: 7, cpap: 2},
		"72 h, ya terminó":             {videos: []domain.VideoBooking{videoAt("2027-03-01 05:30", 72)}, beds: 8, cpap: 2},
		"los de mañana en la mañana": {videos: []domain.VideoBooking{
			videoAt("2027-03-05 05:30", 4), videoAt("2027-03-05 05:35", 12), videoAt("2027-03-05 05:40", 72),
		}, beds: 8, cpap: 2},
		"video sin hora":                  {videos: []domain.VideoBooking{noClock}, beds: 7, cpap: 2},
		"24 h que se mueve":               {sleep: sleepOn(night, 7, 0), videos: []domain.VideoBooking{videoAt(night+" 05:30", 24)}, exclude: "v-" + night + " 05:30", beds: 1, cpap: 1},
		"la noche llena por la que mueve": {sleep: sleepOn(night, 8, 2), exclude: night + "-0", beds: 1, cpap: 1},
	} {
		t.Run(name, func(t *testing.T) {
			at, _ := time.Parse("2006-01-02", night)
			if got := SleepPlacesFree(c.sleep, c.videos, at, false, c.exclude); got != c.beds {
				t.Errorf("camas: got %d, want %d", got, c.beds)
			}
			if got := SleepPlacesFree(c.sleep, c.videos, at, true, c.exclude); got != c.cpap {
				t.Errorf("CPAP: got %d, want %d", got, c.cpap)
			}
		})
	}
}
