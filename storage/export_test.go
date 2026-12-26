package storage

import "os"

// SetRemove replaces how the file source of the category id removes files.
func SetRemove(s *Storage, id string, remove func(root *os.Root, name string) error) {
	for _, c := range s.categories {
		if f, ok := c.Source.(*boundFiles); ok && c.ID == id {
			f.remove = remove
		}
	}
}
