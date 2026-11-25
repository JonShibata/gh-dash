package data

func CurrentLoginName() (string, error) {
	client, err := newGraphQLClient()
	if err != nil {
		return "", nil
	}

	var query struct {
		Viewer struct {
			Login string
		}
	}
	err = client.Query("UserCurrent", &query, nil)
	return query.Viewer.Login, err
}
