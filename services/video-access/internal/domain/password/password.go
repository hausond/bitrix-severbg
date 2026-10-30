// Package password генерирует пароли для учётных записей IPEYE.
package password

import (
	"crypto/rand"
	"math/big"
	"strings"
)

// Length — длина пароля.
const Length = 12

// Алфавит без похожих символов: нет 0/O/o, 1/l/I. Жилец переписывает пароль
// из письма руками — путаница символов здесь частая причина «пароль не подходит».
const (
	upper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	lower  = "abcdefghijkmnpqrstuvwxyz"
	digits = "23456789"
	// Alphabet — все допустимые символы.
	Alphabet = upper + lower + digits
)

// Generate возвращает пароль из Length символов алфавита Alphabet
// (crypto/rand, равномерно). В пароле есть хотя бы одна заглавная,
// одна строчная буква и одна цифра.
func Generate() (string, error) {
	max := big.NewInt(int64(len(Alphabet)))
	buf := make([]byte, Length)
	for {
		for i := range buf {
			n, err := rand.Int(rand.Reader, max)
			if err != nil {
				return "", err
			}
			buf[i] = Alphabet[n.Int64()]
		}
		s := string(buf)
		if strings.ContainsAny(s, upper) && strings.ContainsAny(s, lower) && strings.ContainsAny(s, digits) {
			clear(buf)
			return s, nil
		}
	}
}
