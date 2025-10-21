package server

import (
	"encoding/json"
	"os"
	"sync"

	"golang.org/x/crypto/bcrypt"
)

type User struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
}

var (
	users     = make(map[string]User)
	usersFile string
	userMutex = &sync.RWMutex{}
)

func InitUserManager(file string) error {
	usersFile = file
	return loadUsers()
}

func loadUsers() error {
	userMutex.Lock()
	defer userMutex.Unlock()

	data, err := os.ReadFile(usersFile)
	if err != nil {
		if os.IsNotExist(err) {
			// Create a default admin user if the file doesn't exist
			hashedPassword, _ := bcrypt.GenerateFromPassword([]byte("admin"), bcrypt.DefaultCost)
			users["admin"] = User{Username: "admin", PasswordHash: string(hashedPassword)}
			return saveUsers()
		}
		return err
	}

	return json.Unmarshal(data, &users)
}

func saveUsers() error {
	data, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(usersFile, data, 0644)
}

func GetUser(username string) (User, bool) {
	userMutex.RLock()
	defer userMutex.RUnlock()
	user, ok := users[username]
	return user, ok
}

func CheckPassword(hash, password string) bool {
	err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password))
	return err == nil
}
