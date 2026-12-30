package pool_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quintans/pool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type Foo struct {
	name string
}

func TestBorrowValidate(t *testing.T) {
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Add(1)
	valid := false
	p, err := pool.New(
		ctx,
		func(ctx context.Context) (*Foo, error) { return &Foo{"foo"}, nil },
		func(ctx context.Context, f *Foo) {
			f.name = ""
		},
		pool.Validate(func(ctx context.Context, t *Foo) (bool, error) {
			valid = true
			return true, nil
		}),
	)
	require.NoError(t, err)

	f, err := p.Borrow(ctx)
	require.NoError(t, err)
	assert.False(t, valid)
	assert.Equal(t, "foo", f.name)

	p.Return(ctx, f)

	f, err = p.Borrow(ctx)
	require.NoError(t, err)
	assert.True(t, valid)
}

func TestIdleTimeout(t *testing.T) {
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Add(1)
	p, err := pool.New(
		ctx,
		func(ctx context.Context) (*Foo, error) { return &Foo{"foo"}, nil },
		func(ctx context.Context, f *Foo) {
			f.name = ""
			wg.Done()
		},
		pool.IdleTimeout[Foo](500*time.Millisecond),
		pool.JanitorSleep[Foo](500*time.Millisecond),
	)
	require.NoError(t, err)

	f, err := p.Borrow(ctx)
	require.NoError(t, err)

	p.Return(ctx, f)

	wg.Wait()
	assert.Equal(t, "", f.name)
}

func TestBorrowBlockWithTimeout(t *testing.T) {
	ctx := context.Background()

	p, err := pool.New(
		ctx,
		func(ctx context.Context) (*Foo, error) { return &Foo{"foo"}, nil },
		func(ctx context.Context, f *Foo) {},
		pool.Size[Foo](2),
	)
	require.NoError(t, err)

	// exhaust pool
	for range 2 {
		_, err := p.Borrow(ctx)
		require.NoError(t, err)
	}

	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	// should block
	_, err = p.Borrow(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestGiven_BlockedBorrow_when_Return_then_BorrowShouldUnblock(t *testing.T) {
	ctx := context.Background()

	p, err := pool.New(
		ctx,
		func(ctx context.Context) (*Foo, error) { return &Foo{"foo"}, nil },
		func(ctx context.Context, f *Foo) {},
		pool.Size[Foo](1),
	)
	require.NoError(t, err)

	// exhaust pool
	foo, err := p.Borrow(ctx)
	require.NoError(t, err)

	go func() {
		p.Return(ctx, foo)
	}()

	_, err = p.Borrow(ctx)

	require.NoError(t, err)
}

func TestBorrowTimeout(t *testing.T) {
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Add(1)
	p, err := pool.New(
		ctx,
		func(ctx context.Context) (*Foo, error) { return &Foo{"foo"}, nil },
		func(ctx context.Context, f *Foo) {
			f.name = ""
			wg.Done()
		},
		pool.BorrowTimeout[Foo](500*time.Millisecond),
		pool.JanitorSleep[Foo](500*time.Millisecond),
	)
	require.NoError(t, err)

	f, err := p.Borrow(ctx)
	require.NoError(t, err)

	wg.Wait()
	assert.Equal(t, "", f.name)
}

func TestMinIdle(t *testing.T) {
	ctx := context.Background()

	var counter atomic.Int32
	_, err := pool.New(
		ctx,
		func(ctx context.Context) (*Foo, error) {
			counter.Add(1)
			return &Foo{"foo"}, nil
		},
		func(ctx context.Context, f *Foo) {},
		pool.MinIdle[Foo](3),
	)
	require.NoError(t, err)
	require.Equal(t, int32(3), counter.Load())
}

func TestCancelContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var count atomic.Int32
	p, err := pool.New(
		ctx,
		func(ctx context.Context) (*Foo, error) {
			count.Add(1)
			return &Foo{"foo"}, nil
		},
		func(ctx context.Context, f *Foo) {},
	)
	require.NoError(t, err)

	cancel()
	time.Sleep(100 * time.Millisecond)
	_, err = p.Borrow(ctx)
	require.ErrorIs(t, err, pool.ErrPoolClosed)
}

func newFoo(context.Context) (*Foo, error) { return &Foo{"foo"}, nil }

func TestCancelContextUnblocksBorrow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p, err := pool.New(ctx, newFoo, func(context.Context, *Foo) {}, pool.Size[Foo](1))
	require.NoError(t, err)

	_, err = p.Borrow(ctx)
	require.NoError(t, err)

	time.AfterFunc(100*time.Millisecond, cancel)

	borrowCtx, borrowCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer borrowCancel()
	_, err = p.Borrow(borrowCtx)
	require.ErrorIs(t, err, pool.ErrPoolClosed)
}

func TestCancelContextExpiresWithLiveContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	expireErr := make(chan error, 1)
	_, err := pool.New(
		ctx,
		newFoo,
		func(ctx context.Context, f *Foo) { expireErr <- ctx.Err() },
		pool.MinIdle[Foo](1),
	)
	require.NoError(t, err)

	cancel()
	require.NoError(t, <-expireErr)
}

func TestConcurrentBorrowReturn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var created atomic.Int32
	p, err := pool.New(
		ctx,
		func(context.Context) (*Foo, error) {
			created.Add(1)
			return &Foo{"foo"}, nil
		},
		func(context.Context, *Foo) {},
		pool.Size[Foo](2),
	)
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				f, err := p.Borrow(ctx)
				if !assert.NoError(t, err) {
					return
				}
				p.Return(ctx, f)
			}
		}()
	}
	wg.Wait()

	assert.LessOrEqual(t, created.Load(), int32(2))
}

func TestReturnExpiredObjectIsIgnored(t *testing.T) {
	ctx := context.Background()

	p, err := pool.New(
		ctx,
		newFoo,
		func(ctx context.Context, f *Foo) { f.name = "expired" },
		pool.BorrowTimeout[Foo](time.Millisecond),
	)
	require.NoError(t, err)

	f, err := p.Borrow(ctx)
	require.NoError(t, err)

	time.Sleep(10 * time.Millisecond)
	require.NoError(t, p.CleanUp(ctx))
	require.Equal(t, "expired", f.name)

	p.Return(ctx, f)

	f, err = p.Borrow(ctx)
	require.NoError(t, err)
	assert.Equal(t, "foo", f.name)
}

func TestMinIdleDoesNotExceedSize(t *testing.T) {
	var created atomic.Int32
	_, err := pool.New(
		context.Background(),
		func(context.Context) (*Foo, error) {
			created.Add(1)
			return &Foo{"foo"}, nil
		},
		func(context.Context, *Foo) {},
		pool.Size[Foo](2),
		pool.MinIdle[Foo](5),
	)
	require.NoError(t, err)
	assert.Equal(t, int32(2), created.Load())
}

func TestNewExpiresCreatedObjectsOnError(t *testing.T) {
	errCreate := errors.New("create failed")
	var created, expired int
	_, err := pool.New(
		context.Background(),
		func(context.Context) (*Foo, error) {
			if created == 2 {
				return nil, errCreate
			}
			created++
			return &Foo{"foo"}, nil
		},
		func(context.Context, *Foo) { expired++ },
		pool.MinIdle[Foo](3),
	)
	require.ErrorIs(t, err, errCreate)
	assert.Equal(t, 2, expired)
}

func TestValidateErrorDiscardsObject(t *testing.T) {
	ctx := context.Background()

	errValidate := errors.New("broken")
	expired := 0
	p, err := pool.New(
		ctx,
		newFoo,
		func(context.Context, *Foo) { expired++ },
		pool.Validate(func(context.Context, *Foo) (bool, error) { return false, errValidate }),
	)
	require.NoError(t, err)

	f, err := p.Borrow(ctx)
	require.NoError(t, err)
	p.Return(ctx, f)

	_, err = p.Borrow(ctx)
	require.ErrorIs(t, err, errValidate)
	assert.Equal(t, 1, expired)

	_, err = p.Borrow(ctx)
	require.NoError(t, err)
}

func TestCleanUpUnblocksBorrowWhenMinIdleFails(t *testing.T) {
	ctx := context.Background()

	var calls atomic.Int32
	p, err := pool.New(
		ctx,
		func(context.Context) (*Foo, error) {
			// fails only when called by the clean up
			if calls.Add(1) == 2 {
				return nil, errors.New("create failed")
			}
			return &Foo{"foo"}, nil
		},
		func(context.Context, *Foo) {},
		pool.Size[Foo](1),
		pool.MinIdle[Foo](1),
		pool.BorrowTimeout[Foo](time.Millisecond),
	)
	require.NoError(t, err)

	_, err = p.Borrow(ctx)
	require.NoError(t, err)

	cleanUpErr := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { cleanUpErr <- p.CleanUp(ctx) })

	borrowCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err = p.Borrow(borrowCtx)
	require.NoError(t, err)
	require.Error(t, <-cleanUpErr)
}
