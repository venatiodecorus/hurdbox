package client

import (
	"io"
	"net/http"
)

func (c *Client) LogStreams(id string) ([]string, error) {
	var response struct {
		Streams []string `json:"streams"`
	}
	err := c.do(http.MethodGet, "/v1/cells/"+id+"/logs", nil, &response)
	return response.Streams, err
}

func (c *Client) Log(id, stream string) (string, error) {
	request, err := http.NewRequest(http.MethodGet, "http://hurdbox/v1/cells/"+id+"/logs?stream="+stream, nil)
	if err != nil {
		return "", err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", &APIError{Status: response.StatusCode, Message: response.Status}
	}
	data, err := io.ReadAll(response.Body)
	return string(data), err
}
