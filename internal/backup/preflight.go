package backup

import (
	"context"
	"fmt"
)

// PartCheckError lists the original 1-based numbers, including for single-part restores.
type PartCheckError struct {
	Missing, WrongSize []int
}

func (e *PartCheckError) Error() string {
	return fmt.Sprintf("missing or mismatched parts %v, wrong size %v", e.Missing, e.WrongSize)
}

// Keep the read lock across the preflight and the entire restore. Store.Get
// still refreshes the document reference in case a long transfer outlives it.
func (s *Service) openRestore(ctx context.Context, id string, number int) (File, error) {
	f, err := s.openRead(id)
	if err != nil {
		return File{}, err
	}
	if err = s.checkParts(ctx, f, number); err != nil {
		s.endRead(id)
		return File{}, err
	}
	return f, nil
}

func (s *Service) checkParts(ctx context.Context, f File, number int) error {
	if number < 0 || number > len(f.Parts) {
		return ErrInvalid
	}
	start, end := 0, len(f.Parts)
	if number > 0 {
		start, end = number-1, number
	}
	refs := make([]DocumentRef, end-start)
	for i, p := range f.Parts[start:end] {
		refs[i] = DocumentRef{ID: p.MessageID, Key: partKey(f.ID, start+i+1)}
	}
	sizes, err := s.store.DocumentSizes(ctx, f.Channel, refs)
	if err != nil {
		return fmt.Errorf("inspect backup documents: %w", err)
	}
	if len(sizes) != len(refs) {
		return ErrIntegrity
	}
	var problem PartCheckError
	for i, size := range sizes {
		index := start + i
		if size < 0 {
			problem.Missing = append(problem.Missing, index+1)
		} else if size != f.Parts[index].Size {
			problem.WrongSize = append(problem.WrongSize, index+1)
		}
	}
	if len(problem.Missing)+len(problem.WrongSize) > 0 {
		return &problem
	}
	return ctx.Err()
}
