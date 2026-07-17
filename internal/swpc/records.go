package swpc

// GOESRecord is one sample from the GOES primary-satellite feeds (x-ray flux,
// integral protons, integral electrons), which all share the same shape.
type GOESRecord struct {
	TimeTag   string   `json:"time_tag"`
	Satellite int      `json:"satellite"`
	Flux      *float64 `json:"flux"`
	Energy    string   `json:"energy"`
}

// WindRecord is one sample from the real-time solar wind plasma feed.
type WindRecord struct {
	TimeTag     string   `json:"time_tag"`
	Active      bool     `json:"active"`
	Source      string   `json:"source"`
	Speed       *float64 `json:"proton_speed"`
	Temperature *float64 `json:"proton_temperature"`
	Density     *float64 `json:"proton_density"`
}

// MagRecord is one sample from the real-time solar wind magnetometer feed.
type MagRecord struct {
	TimeTag string   `json:"time_tag"`
	Active  bool     `json:"active"`
	Source  string   `json:"source"`
	Bt      *float64 `json:"bt"`
	BxGSM   *float64 `json:"bx_gsm"`
	ByGSM   *float64 `json:"by_gsm"`
	BzGSM   *float64 `json:"bz_gsm"`
}

// KpRecord is one sample from the 1-minute estimated planetary K-index feed.
type KpRecord struct {
	TimeTag     string   `json:"time_tag"`
	EstimatedKp *float64 `json:"estimated_kp"`
}

// Kp3hRecord is one sample from the 3-hourly official planetary K-index
// product.
type Kp3hRecord struct {
	TimeTag string   `json:"time_tag"`
	Kp      *float64 `json:"Kp"`
}

// RegionRecord is one numbered solar region observation from the solar
// regions feed.
type RegionRecord struct {
	ObservedDate      string   `json:"observed_date"`
	Region            int      `json:"region"`
	Location          string   `json:"location"`
	Area              *float64 `json:"area"`
	SpotClass         string   `json:"spot_class"`
	NumberSpots       *float64 `json:"number_spots"`
	MagClass          string   `json:"mag_class"`
	CXrayEvents       *float64 `json:"c_xray_events"`
	MXrayEvents       *float64 `json:"m_xray_events"`
	XXrayEvents       *float64 `json:"x_xray_events"`
	CFlareProbability *float64 `json:"c_flare_probability"`
	MFlareProbability *float64 `json:"m_flare_probability"`
	XFlareProbability *float64 `json:"x_flare_probability"`
	ProtonProbability *float64 `json:"proton_probability"`
}

// AlertRecord is one entry from the alerts/watches/warnings product.
type AlertRecord struct {
	ProductID     string `json:"product_id"`
	IssueDatetime string `json:"issue_datetime"`
	Message       string `json:"message"`
}

// CycleRecord is one monthly entry from the observed solar cycle indices
// feed.
type CycleRecord struct {
	TimeTag string   `json:"time-tag"`
	SSN     *float64 `json:"ssn"`
	F107    *float64 `json:"f10.7"`
}
