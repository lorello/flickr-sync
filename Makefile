.PHONY: test build install-units

test:
	go test ./...

build:
	mkdir -p $(HOME)/bin
	go build -o $(HOME)/bin/flickr-sync ./cmd/flickr-sync

# Non abilita il timer: lo abilita l'utente dopo la palestra.
install-units:
	mkdir -p $(HOME)/.config/systemd/user
	cp deploy/*.service deploy/*.timer $(HOME)/.config/systemd/user/
	systemctl --user daemon-reload
