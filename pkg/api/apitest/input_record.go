package apitest

// ReadInputLaunchRecord returns the actual persisted JSON, without decoding
// through the candidate's types. Mixed-version tests use the frozen decoder.
// Tests of persisted wire compatibility must reuse this raw-record reader.
func ReadInputLaunchRecord(dbPath, storeID, token string) ([]byte, error) {
	db, err := openRawStore(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var data []byte
	err = db.QueryRow(`SELECT record FROM input_launches WHERE store_id=? AND launch_token=?`, storeID, token).Scan(&data)
	return data, err
}
